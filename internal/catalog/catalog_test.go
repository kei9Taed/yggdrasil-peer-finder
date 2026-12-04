package catalog

import (
	"encoding/json"
	"testing"
)

const key = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

func TestParseFiltersAndPinsKey(t *testing.T) {
	list := `{
	  "germany.md": {
	    "tls://good.example:443": {"up": true, "key": "` + key + `", "states": "**********"},
	    "tls://flaky.example:443": {"up": true, "states": "*.*.*.*.*."},
	    "tcp://down.example:1": {"up": false, "states": "**********"},
	    "quic://q.example:443": {"up": true, "states": "**********"},
	    "http://bad.example:1": {"up": true, "states": "**********"},
	    "tls://frag.example:1?a=1#note": {"up": true, "key": "` + key + `", "states": "**********"},
	    "tls://inject.example:1": {"up": true, "key": "ab&x=1", "states": "**********"}
	  },
	  "france.md": {
	    "tls://mine.example:1": {"up": true, "states": "**********"}
	  }
	}`
	out, err := Parse([]byte(list), []string{"tls", "tcp"}, 0.9, 500, map[string]bool{
		"tls://mine.example:1": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 {
		t.Fatalf("got %d entries: %+v", len(out), out)
	}
	if out[0].URI != "tls://frag.example:1?a=1&key="+key+"#note" {
		t.Fatalf("fragment/key = %q", out[0].URI)
	}
	if out[1].URI != "tls://good.example:443?key="+key {
		t.Fatalf("good/key = %q", out[1].URI)
	}
	if out[2].URI != "tls://inject.example:1" {
		t.Fatalf("injection key must not be pinned: %q", out[2].URI)
	}
	if out[1].Country != "Germany" {
		t.Fatalf("country = %q", out[1].Country)
	}
}

func TestParseToleratesNullFields(t *testing.T) {
	list := `{"a.md": {
	  "tls://n.example:1": {"up": true, "states": null},
	  "tls://m.example:1": {"states": "**********"},
	  "tls://null.example:1": null
	}}`
	out, err := Parse([]byte(list), []string{"tls"}, 0.9, 500, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Fatalf("expected no candidates, got %+v", out)
	}
}

func TestBaseURI(t *testing.T) {
	got, err := BaseURI("TLS://Example.NET:443?key=abc#frag")
	if err != nil {
		t.Fatal(err)
	}
	if got != "tls://example.net:443" {
		t.Fatalf("got %q", got)
	}
}

func TestUptime(t *testing.T) {
	if v := uptime("********.*"); v != 0.9 {
		t.Fatalf("uptime = %v", v)
	}
	if v := uptime(""); v != 0 {
		t.Fatalf("empty uptime = %v", v)
	}
}

func TestJSONRoundTripSanity(t *testing.T) {
	// Keep the file's encoding/json import exercised independently of Parse.
	var v map[string]any
	if err := json.Unmarshal([]byte(`{"ok":true}`), &v); err != nil || v["ok"] != true {
		t.Fatalf("json: %v %v", v, err)
	}
}
