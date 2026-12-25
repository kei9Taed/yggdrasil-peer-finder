package picker

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"yggpicker/internal/admin"
	"yggpicker/internal/catalog"
	"yggpicker/internal/config"
)

type fakeAdmin struct {
	mu      sync.Mutex
	peers   map[string]admin.Peer
	tree    map[string]string
	latency map[string]time.Duration
}

func newFakeAdmin() *fakeAdmin {
	return &fakeAdmin{
		peers:   make(map[string]admin.Peer),
		tree:    make(map[string]string),
		latency: make(map[string]time.Duration),
	}
}

func (f *fakeAdmin) setPeer(uri, key string, latency time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.peers[uri] = admin.Peer{URI: uri, Up: true, PublicKey: key, Latency: latency}
	f.latency[uri] = latency
}

func (f *fakeAdmin) serve(t *testing.T, sock string) {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.handle(conn)
		}
	}()
}

func (f *fakeAdmin) handle(conn net.Conn) {
	defer conn.Close()
	var req struct {
		Request   string          `json:"request"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	var resp any
	switch req.Request {
	case "getPeers":
		f.mu.Lock()
		peers := make([]admin.Peer, 0, len(f.peers))
		for _, p := range f.peers {
			peers = append(peers, p)
		}
		f.mu.Unlock()
		resp = map[string]any{"peers": peers}
	case "getTree":
		f.mu.Lock()
		tree := make([]admin.TreeEntry, 0, len(f.tree))
		for k, parent := range f.tree {
			tree = append(tree, admin.TreeEntry{PublicKey: k, Parent: parent})
		}
		f.mu.Unlock()
		resp = map[string]any{"tree": tree}
	case "addPeer":
		var args struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(req.Arguments, &args)
		f.mu.Lock()
		key := f.peers[args.URI].PublicKey
		if key == "" {
			key = "key-" + args.URI
		}
		lat := f.latency[args.URI]
		if lat == 0 {
			lat = 30 * time.Millisecond
		}
		f.peers[args.URI] = admin.Peer{URI: args.URI, Up: true, PublicKey: key, Latency: lat}
		f.mu.Unlock()
		resp = map[string]any{}
	case "removePeer":
		var args struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(req.Arguments, &args)
		f.mu.Lock()
		delete(f.peers, args.URI)
		f.mu.Unlock()
		resp = map[string]any{}
	default:
		_ = json.NewEncoder(conn).Encode(map[string]any{"status": "error", "error": "unknown request"})
		return
	}
	_ = json.NewEncoder(conn).Encode(map[string]any{"status": "success", "response": resp})
}

func TestStageBRanksAndKeepsWinner(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "admin.sock")
	f := newFakeAdmin()
	// a: 40ms, deep (depth 4) => 40*5 = 200.
	// b: 20ms, child of root (depth 1) => 20*2 = 40.
	f.setPeer("tls://a:1", "aa", 40*time.Millisecond)
	f.setPeer("tls://b:1", "bb", 20*time.Millisecond)
	f.tree = map[string]string{
		"01": "01",
		"aa": "02", "02": "03", "03": "04", "04": "01",
		"bb": "01",
	}
	f.serve(t, sock)

	cfg := config.Default()
	cfg.Admin = "unix://" + sock
	cfg.StateFile = filepath.Join(dir, "state.json")
	cfg.LinkUpTimeout = config.Duration{Duration: 2 * time.Second}
	cfg.Settle = config.Duration{Duration: 0}
	cfg.TreeWait = config.Duration{Duration: 2 * time.Second}
	cfg.EnforceSingle = true
	p := New(cfg, log.New(io.Discard, "", 0))

	top := []Cand{
		{Entry: catalog.Entry{URI: "tls://a:1", Host: "a", Country: "x"}, IP: net.ParseIP("1.2.3.4")},
		{Entry: catalog.Entry{URI: "tls://b:1", Host: "b", Country: "x"}, IP: net.ParseIP("5.6.7.8")},
	}
	res, err := p.stageB(context.Background(), top, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != "switch" || res.Switch != "tls://b:1" || res.Main != "tls://b:1" {
		t.Fatalf("result = %+v", res)
	}
	if res.Backup != "tls://a:1" {
		t.Fatalf("backup = %q", res.Backup)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.peers["tls://a:1"]; ok {
		t.Fatalf("loser probe link was not removed: %+v", f.peers)
	}
	if _, ok := f.peers["tls://b:1"]; !ok {
		t.Fatalf("winner link was removed: %+v", f.peers)
	}
}

func TestApplyEnforcesSingleLink(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "admin.sock")
	f := newFakeAdmin()
	f.setPeer("tls://old:1", "old", 10*time.Millisecond)
	f.setPeer("tls://new:1", "new", 10*time.Millisecond)
	f.serve(t, sock)

	cfg := config.Default()
	cfg.Admin = "unix://" + sock
	cfg.StateFile = filepath.Join(dir, "state.json")
	cfg.EnforceSingle = true
	p := New(cfg, log.New(io.Discard, "", 0))
	st := &State{}
	res := &Result{Verdict: "switch", Main: "tls://new:1", Backup: "tls://old:1"}

	if err := p.Apply(context.Background(), res, st, true); err != nil {
		t.Fatal(err)
	}
	if st.Main != "tls://new:1" || st.Backup != "tls://old:1" {
		t.Fatalf("state = %+v", st)
	}
	loaded, err := LoadState(cfg.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Main != st.Main {
		t.Fatalf("saved state = %+v", loaded)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.peers["tls://new:1"]; !ok {
		t.Fatalf("main was removed: %+v", f.peers)
	}
	if _, ok := f.peers["tls://old:1"]; ok {
		t.Fatalf("extra link survived: %+v", f.peers)
	}
}

func TestStageBSelectsTopN(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "admin.sock")
	f := newFakeAdmin()
	// a is deep and slow, b is a child of root, c is the root itself.
	f.setPeer("tls://a:1", "aa", 40*time.Millisecond)
	f.setPeer("tls://b:1", "bb", 20*time.Millisecond)
	f.setPeer("tls://c:1", "01", 10*time.Millisecond)
	f.tree = map[string]string{
		"01": "01",
		"aa": "02", "02": "03", "03": "04", "04": "01",
		"bb": "01",
	}
	f.serve(t, sock)

	cfg := config.Default()
	cfg.Admin = "unix://" + sock
	cfg.StateFile = filepath.Join(dir, "state.json")
	cfg.LinkUpTimeout = config.Duration{Duration: 2 * time.Second}
	cfg.Settle = config.Duration{Duration: 0}
	cfg.TreeWait = config.Duration{Duration: 2 * time.Second}
	cfg.TopN = 2
	p := New(cfg, log.New(io.Discard, "", 0))

	top := []Cand{
		{Entry: catalog.Entry{URI: "tls://a:1", Host: "a", Country: "x"}, IP: net.ParseIP("1.2.3.4")},
		{Entry: catalog.Entry{URI: "tls://b:1", Host: "b", Country: "x"}, IP: net.ParseIP("5.6.7.8")},
		{Entry: catalog.Entry{URI: "tls://c:1", Host: "c", Country: "x"}, IP: net.ParseIP("9.8.7.6")},
	}
	res, err := p.stageB(context.Background(), top, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Main != "tls://c:1" {
		t.Fatalf("main = %q", res.Main)
	}
	if len(res.Selected) != 2 || res.Selected[0] != "tls://c:1" || res.Selected[1] != "tls://b:1" {
		t.Fatalf("selected = %v", res.Selected)
	}
	if res.Backup != "tls://a:1" {
		t.Fatalf("backup = %q", res.Backup)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, uri := range []string{"tls://b:1", "tls://c:1"} {
		if _, ok := f.peers[uri]; !ok {
			t.Fatalf("selected peer %s was removed: %+v", uri, f.peers)
		}
	}
	if _, ok := f.peers["tls://a:1"]; ok {
		t.Fatalf("unselected peer survived: %+v", f.peers)
	}
}

func TestApplyKeepsSelectedPeerSet(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "admin.sock")
	f := newFakeAdmin()
	f.setPeer("tls://a:1", "aa", 10*time.Millisecond)
	f.setPeer("tls://b:1", "bb", 10*time.Millisecond)
	f.setPeer("tls://c:1", "cc", 10*time.Millisecond)
	f.serve(t, sock)

	cfg := config.Default()
	cfg.Admin = "unix://" + sock
	cfg.StateFile = filepath.Join(dir, "state.json")
	cfg.TopN = 2
	cfg.EnforceSingle = false
	p := New(cfg, log.New(io.Discard, "", 0))
	st := &State{}
	res := &Result{
		Verdict:  "switch",
		Main:     "tls://a:1",
		Backup:   "tls://c:1",
		Selected: []string{"tls://a:1", "tls://b:1"},
	}

	if err := p.Apply(context.Background(), res, st, false); err != nil {
		t.Fatal(err)
	}
	if len(st.Peers) != 2 || st.Peers[0] != "tls://a:1" || st.Peers[1] != "tls://b:1" {
		t.Fatalf("state peers = %v", st.Peers)
	}
	loaded, err := LoadState(cfg.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Peers) != 2 {
		t.Fatalf("saved peers = %v", loaded.Peers)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, uri := range []string{"tls://a:1", "tls://b:1"} {
		if _, ok := f.peers[uri]; !ok {
			t.Fatalf("selected peer %s was removed: %+v", uri, f.peers)
		}
	}
	if _, ok := f.peers["tls://c:1"]; ok {
		t.Fatalf("extra link survived: %+v", f.peers)
	}
}

func TestReplacePeerURI(t *testing.T) {
	got := replacePeerURI([]string{"tls://a:1", "tls://b:1"}, "tls://a:1", "tls://c:1")
	if len(got) != 2 || got[0] != "tls://c:1" || got[1] != "tls://b:1" {
		t.Fatalf("replace = %v", got)
	}
	got = replacePeerURI(nil, "tls://a:1", "tls://c:1")
	if len(got) != 1 || got[0] != "tls://c:1" {
		t.Fatalf("empty replace = %v", got)
	}
}
