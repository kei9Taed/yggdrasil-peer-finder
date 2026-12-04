package admin

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestClientUnixRequestsAndResponse(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	got := make(chan map[string]any, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var req map[string]any
		if err := json.NewDecoder(conn).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		got <- req
		_ = json.NewEncoder(conn).Encode(map[string]any{
			"status": "success",
			"response": map[string]any{
				"peers": []map[string]any{{
					"remote":  "tls://example.net:443",
					"up":      true,
					"inbound": false,
					"key":     "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
					"latency": int64(12 * time.Millisecond),
				}},
			},
		})
	}()

	c := New("unix://"+sock, 2*time.Second)
	peers, err := c.GetPeers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(peers) != 1 || peers[0].URI != "tls://example.net:443" || !peers[0].Up {
		t.Fatalf("unexpected peers: %+v", peers)
	}
	if peers[0].Latency != 12*time.Millisecond {
		t.Fatalf("latency = %v, want 12ms", peers[0].Latency)
	}

	req := <-got
	if req["request"] != "getPeers" {
		t.Fatalf("request = %v", req["request"])
	}
	args, ok := req["arguments"].(map[string]any)
	if !ok || len(args) != 0 {
		t.Fatalf("arguments = %#v", req["arguments"])
	}
}

func TestClientAddPeerArguments(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	got := make(chan map[string]any, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var req map[string]any
		if err := json.NewDecoder(conn).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		got <- req
		_ = json.NewEncoder(conn).Encode(map[string]any{"status": "success", "response": map[string]any{}})
	}()

	c := New(sock, 2*time.Second) // bare path is accepted as unix
	if err := c.AddPeer(context.Background(), "tls://example.net:443"); err != nil {
		t.Fatal(err)
	}
	req := <-got
	args, ok := req["arguments"].(map[string]any)
	if !ok || args["uri"] != "tls://example.net:443" {
		t.Fatalf("arguments = %#v", req["arguments"])
	}
}

func TestParseEndpoint(t *testing.T) {
	tests := []struct {
		in, network, address string
	}{
		{"unix:///run/yggdrasil.sock", "unix", "/run/yggdrasil.sock"},
		{"tcp://127.0.0.1:9001", "tcp", "127.0.0.1:9001"},
		{"/tmp/ygg.sock", "unix", "/tmp/ygg.sock"},
	}
	for _, tt := range tests {
		n, a, err := parseEndpoint(tt.in)
		if err != nil || n != tt.network || a != tt.address {
			t.Fatalf("%s -> %s %s %v, want %s %s", tt.in, n, a, err, tt.network, tt.address)
		}
	}
	_ = os.Remove("nonexistent")
}
