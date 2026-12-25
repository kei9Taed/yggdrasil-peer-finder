package picker

import (
	"context"
	"math"
	"net"
	"sort"
	"testing"
	"time"

	"yggpicker/internal/admin"
	"yggpicker/internal/catalog"
)

func TestTreeInfo(t *testing.T) {
	tree := map[string]string{
		"01": "01",
		"02": "01",
		"03": "02",
	}
	if root, depth, ok := treeInfo(tree, "03"); !ok || root != "01" || depth != 2 {
		t.Fatalf("got %s %d %v", root, depth, ok)
	}
	if _, _, ok := treeInfo(tree, "09"); ok {
		t.Fatal("unknown key must fail")
	}
	loop := map[string]string{"02": "03", "03": "02"}
	if _, _, ok := treeInfo(loop, "03"); ok {
		t.Fatal("loop must fail")
	}
}

func TestNetworkRoot(t *testing.T) {
	if got := networkRoot([]string{"05", "05", "01"}, ""); got != "05" {
		t.Fatalf("majority root = %q", got)
	}
	if got := networkRoot([]string{"05", "07"}, "07"); got != "07" {
		t.Fatalf("tie should prefer current = %q", got)
	}
	if got := networkRoot([]string{"07", "05"}, ""); got != "05" {
		t.Fatalf("tie should prefer smaller = %q", got)
	}
	if got := networkRoot(nil, ""); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

func TestDecideHysteresis(t *testing.T) {
	row := func(uri string, score float64) Row {
		return Row{URI: uri, Usable: true, Score: &score}
	}
	if verdict, _, _ := decide(100, []Row{row("a", 90)}, 0.15); verdict != "small_gain" {
		t.Fatalf("90 vs 100: %s", verdict)
	}
	verdict, uri, gain := decide(100, []Row{row("a", 80)}, 0.15)
	if verdict != "switch" || uri != "a" || gain == nil || *gain != 20 {
		t.Fatalf("80 vs 100: %s %s %v", verdict, uri, gain)
	}
	if verdict, _, _ := decide(50, []Row{row("a", 80)}, 0.15); verdict != "current_best" {
		t.Fatalf("80 vs 50: %s", verdict)
	}
	if verdict, _, _ := decide(math.Inf(1), []Row{row("a", 300)}, 0.15); verdict != "switch" {
		t.Fatalf("current down: %s", verdict)
	}
	if verdict, _, _ := decide(math.Inf(1), nil, 0.15); verdict != "none_passed" {
		t.Fatalf("no rows: %s", verdict)
	}
}

func TestRankScoresLatencyTimesDepth(t *testing.T) {
	top := []Cand{
		{Entry: catalog.Entry{URI: "tls://a:1", Host: "a", Country: "x"}, IP: net.ParseIP("1.2.3.4")},
		{Entry: catalog.Entry{URI: "tls://b:1", Host: "b", Country: "x"}, IP: net.ParseIP("1.2.3.5")},
		{Entry: catalog.Entry{URI: "tls://c:1", Host: "c", Country: "x"}, IP: net.ParseIP("1.2.3.6")},
		{Entry: catalog.Entry{URI: "tls://d:1", Host: "d", Country: "x"}, IP: net.ParseIP("1.2.3.7")},
		{Entry: catalog.Entry{URI: "tls://e:1", Host: "e", Country: "x"}, IP: net.ParseIP("1.2.3.8")},
	}
	links := []admin.Peer{
		{URI: "tls://a:1", Up: true, PublicKey: "aa", Latency: 10 * time.Millisecond},
		{URI: "tls://b:1", Up: true, PublicKey: "bb", Latency: 25 * time.Millisecond},
		{URI: "tls://c:1", Up: true, PublicKey: "cc", Latency: 30 * time.Millisecond},
		{URI: "tls://d:1", Up: true, PublicKey: "dd", Latency: 1 * time.Millisecond},
		{URI: "tls://e:1", Up: true, PublicKey: "ee", Latency: 0},
		{URI: "tls://cur:1", Up: true, PublicKey: "c0", Latency: 40 * time.Millisecond},
	}
	tree := map[string]string{
		"01": "01",
		"aa": "x1", "x1": "x2", "x2": "x3", "x3": "x4", "x4": "x5", "x5": "01", // depth 6
		"bb": "01",             // depth 1
		"cc": "01",             // depth 0
		"dd": "99", "99": "99", // other root
		// ee has no tree entry
		"c0": "02", "02": "01", // current depth 2
	}
	p := &Picker{}
	rows, current := p.rank(top, links, tree, map[string]bool{"tls://cur:1": true}, "tls://cur:1")

	got := make([]string, 0, len(rows))
	for _, r := range rows {
		got = append(got, r.URI)
	}
	want := []string{"tls://b:1", "tls://c:1", "tls://a:1", "tls://d:1", "tls://e:1"}
	if len(got) != len(want) {
		t.Fatalf("rows = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("rows = %v, want %v", got, want)
		}
	}
	if rows[0].Score == nil || *rows[0].Score != 50 {
		t.Fatalf("b score = %v", rows[0].Score)
	}
	if rows[1].Score == nil || *rows[1].Score != 60 {
		t.Fatalf("c score = %v", rows[1].Score)
	}
	if rows[2].Score == nil || *rows[2].Score != 70 {
		t.Fatalf("a score = %v", rows[2].Score)
	}
	if rows[3].Usable || rows[3].Reason != "other_network" {
		t.Fatalf("d = %+v", rows[3])
	}
	if rows[4].Usable || rows[4].Reason != "no_tree" {
		t.Fatalf("e = %+v", rows[4])
	}
	if math.Abs(current-120) > 0.001 {
		t.Fatalf("current = %v, want 120", current)
	}
}

func TestPickBackupDiversity(t *testing.T) {
	ip := func(s string) net.IP { return net.ParseIP(s) }
	rows := []Row{
		{URI: "tls://main:1", Usable: true, IP: ip("1.2.3.4"), Score: ptr(10.0)},
		{URI: "tls://same24:1", Usable: true, IP: ip("1.2.3.99"), Score: ptr(20.0)},
		{URI: "tls://other:1", Usable: true, IP: ip("5.6.7.8"), Score: ptr(30.0)},
	}
	if got := pickBackup(rows, []string{"tls://main:1"}, ip("1.2.3.4")); got != "tls://other:1" {
		t.Fatalf("backup = %q", got)
	}
	if got := pickBackup(rows, []string{"tls://main:1"}, nil); got != "" {
		t.Fatalf("no main ip -> %q", got)
	}
}

func TestSameNet(t *testing.T) {
	if !sameNet(net.ParseIP("1.2.3.4"), net.ParseIP("1.2.3.250")) {
		t.Fatal("same /24")
	}
	if sameNet(net.ParseIP("1.2.3.4"), net.ParseIP("1.2.4.4")) {
		t.Fatal("different /24")
	}
	if !sameNet(net.ParseIP("2a01:1:2:ffff::1"), net.ParseIP("2a01:1:2:1::5")) {
		t.Fatal("same /48")
	}
	if sameNet(net.ParseIP("2a01:1:2::1"), net.ParseIP("2a01:1:3::1")) {
		t.Fatal("different /48")
	}
}

func TestIsPublic(t *testing.T) {
	public := []string{"1.1.1.1", "176.114.228.31", "2a01:4f8::1"}
	private := []string{"127.0.0.1", "10.1.2.3", "192.168.0.1", "172.16.0.1",
		"169.254.1.1", "100.64.0.1", "0.0.0.0", "::1", "fe80::1", "fd00::1",
		"200:1::1", "302:1::1"}
	for _, s := range public {
		if !IsPublic(net.ParseIP(s)) {
			t.Fatalf("%s should be public", s)
		}
	}
	for _, s := range private {
		if IsPublic(net.ParseIP(s)) {
			t.Fatalf("%s should be non-public", s)
		}
	}
}

func TestStatsScore(t *testing.T) {
	clean := stats{sent: 5, rtts: []float64{20, 20, 20, 20, 20}}
	if got := clean.score(40); got != 20 {
		t.Fatalf("clean = %v", got)
	}
	lossy := stats{sent: 5, rtts: []float64{20, 20, 20, 20}}
	if got := lossy.score(40); got != 220 {
		t.Fatalf("lossy = %v", got)
	}
	if got := (stats{sent: 5, rtts: []float64{20, 20}}).score(40); !math.IsInf(got, 1) {
		t.Fatalf("too few probes = %v", got)
	}
	if got := (stats{sent: 10, rtts: []float64{20, 20, 20}}).score(40); !math.IsInf(got, 1) {
		t.Fatalf("70%% loss = %v", got)
	}
}

func TestTCPProbeLocal(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	st := tcpProbe(context.Background(), ln.Addr().String(), 3, time.Second)
	if st.received() != 3 {
		t.Fatalf("received %d", st.received())
	}
	if st.score(40) == math.Inf(1) {
		t.Fatal("local TCP should score")
	}
}

func ptr[T any](v T) *T { return &v }

func TestRowsSortStable(t *testing.T) {
	rows := []Row{{URI: "b"}, {URI: "a"}}
	sort.Slice(rows, func(i, j int) bool { return rows[i].URI < rows[j].URI })
	if rows[0].URI != "a" {
		t.Fatal(rows)
	}
}
