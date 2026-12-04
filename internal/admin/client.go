package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// Peer is a getPeers entry. Latency is a Go time.Duration, so JSON carries
// nanoseconds. Yggdrasil's own value is an EWMA of router signature-response
// time, not a raw link RTT (see yggdrasil-go issue #1403).
type Peer struct {
	URI       string        `json:"remote"`
	Up        bool          `json:"up"`
	Inbound   bool          `json:"inbound"`
	IPAddress string        `json:"address"`
	PublicKey string        `json:"key"`
	Port      uint64        `json:"port"`
	Priority  uint64        `json:"priority"`
	Cost      uint64        `json:"cost"`
	Uptime    float64       `json:"uptime"`
	Latency   time.Duration `json:"latency"`
	LastError string        `json:"last_error"`
}

// TreeEntry is a getTree entry. Parent is the hex public key of the parent.
type TreeEntry struct {
	PublicKey string `json:"key"`
	Parent    string `json:"parent"`
	IPAddress string `json:"address"`
	Sequence  uint64 `json:"sequence"`
}

type request struct {
	Request   string `json:"request"`
	Arguments any    `json:"arguments,omitempty"`
	KeepAlive bool   `json:"keepalive,omitempty"`
}

type response struct {
	Status   string          `json:"status"`
	Error    string          `json:"error"`
	Response json.RawMessage `json:"response"`
}

// Client speaks the yggdrasil admin JSON protocol. It opens one connection per
// call; the admin socket is cheap and this avoids stale keepalive state.
type Client struct {
	Endpoint string
	Timeout  time.Duration
}

func New(endpoint string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &Client{Endpoint: endpoint, Timeout: timeout}
}

func (c *Client) Call(ctx context.Context, verb string, args any) (json.RawMessage, error) {
	network, address, err := parseEndpoint(c.Endpoint)
	if err != nil {
		return nil, err
	}
	if args == nil {
		args = map[string]string{}
	}

	dialer := net.Dialer{Timeout: c.Timeout}
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, fmt.Errorf("dial admin %s: %w", c.Endpoint, err)
	}
	defer conn.Close()

	deadline := time.Now().Add(c.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)

	enc := json.NewEncoder(conn)
	if err := enc.Encode(request{Request: verb, Arguments: args}); err != nil {
		return nil, fmt.Errorf("write %s: %w", verb, err)
	}

	var resp response
	dec := json.NewDecoder(conn)
	if err := dec.Decode(&resp); err != nil {
		return nil, fmt.Errorf("read %s: %w", verb, err)
	}
	if strings.EqualFold(resp.Status, "error") {
		if resp.Error == "" {
			resp.Error = "admin socket returned an error without text"
		}
		return nil, fmt.Errorf("%s: %s", verb, resp.Error)
	}
	return resp.Response, nil
}

func (c *Client) GetPeers(ctx context.Context) ([]Peer, error) {
	raw, err := c.Call(ctx, "getPeers", map[string]string{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Peers []Peer `json:"peers"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode getPeers: %w", err)
	}
	return out.Peers, nil
}

func (c *Client) GetTree(ctx context.Context) ([]TreeEntry, error) {
	raw, err := c.Call(ctx, "getTree", map[string]string{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Tree []TreeEntry `json:"tree"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode getTree: %w", err)
	}
	return out.Tree, nil
}

func (c *Client) AddPeer(ctx context.Context, uri string) error {
	_, err := c.Call(ctx, "addPeer", map[string]string{"uri": uri})
	return err
}

func (c *Client) RemovePeer(ctx context.Context, uri string) error {
	_, err := c.Call(ctx, "removePeer", map[string]string{"uri": uri})
	return err
}

func parseEndpoint(endpoint string) (network, address string, err error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return "", "", fmt.Errorf("empty admin endpoint")
	}
	if strings.HasPrefix(endpoint, "/") {
		return "unix", endpoint, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", "", fmt.Errorf("parse admin endpoint %q: %w", endpoint, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "unix":
		if u.Path == "" {
			return "", "", fmt.Errorf("unix admin endpoint has no path: %q", endpoint)
		}
		return "unix", u.Path, nil
	case "tcp":
		if u.Host == "" {
			return "", "", fmt.Errorf("tcp admin endpoint has no host: %q", endpoint)
		}
		return "tcp", u.Host, nil
	default:
		return "", "", fmt.Errorf("unsupported admin endpoint scheme %q", u.Scheme)
	}
}
