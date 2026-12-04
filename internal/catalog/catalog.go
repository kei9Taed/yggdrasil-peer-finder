package catalog

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Entry is one usable public peer from publicnodes.json.
type Entry struct {
	URI     string
	Country string
	Host    string
	Port    string
}

type rawEntry struct {
	Up     bool   `json:"up"`
	Key    string `json:"key"`
	States string `json:"states"`
}

// Fetch downloads the catalog from the first working URL. If every download
// fails, a cached copy younger than maxAge is used instead.
func Fetch(ctx context.Context, urls []string, cacheFile string, maxAge, timeout time.Duration) ([]byte, error) {
	client := &http.Client{Timeout: timeout}
	var errs []string
	for _, u := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", u, err))
			continue
		}
		req.Header.Set("User-Agent", "ygg-picker/1.0")
		resp, err := client.Do(req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", u, err))
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if readErr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", u, readErr))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			errs = append(errs, fmt.Sprintf("%s: HTTP %d", u, resp.StatusCode))
			continue
		}
		if err := writeFileAtomic(cacheFile, body); err != nil {
			// A cache write failure must not discard a good download.
			errs = append(errs, fmt.Sprintf("cache write: %v", err))
		}
		return body, nil
	}

	if cacheFile != "" {
		if st, err := os.Stat(cacheFile); err == nil && time.Since(st.ModTime()) <= maxAge {
			if body, err := os.ReadFile(cacheFile); err == nil {
				return body, nil
			}
		}
	}
	return nil, fmt.Errorf("no catalog source worked: %s", strings.Join(errs, "; "))
}

// Parse filters the catalog down to candidates this core can actually dial.
func Parse(data []byte, schemes []string, minUptime float64, maxCandidates int, skip map[string]bool) ([]Entry, error) {
	var files map[string]map[string]json.RawMessage
	if err := json.Unmarshal(data, &files); err != nil {
		return nil, fmt.Errorf("parse catalog: %w", err)
	}

	allowed := make(map[string]bool, len(schemes))
	for _, s := range schemes {
		allowed[strings.ToLower(s)] = true
	}

	seen := make(map[string]bool)
	out := make([]Entry, 0, 512)
	for file, peers := range files {
		country := countryName(file)
		for rawURI, raw := range peers {
			if len(raw) == 0 || string(raw) == "null" {
				continue
			}
			var e rawEntry
			if err := json.Unmarshal(raw, &e); err != nil {
				continue
			}
			if !e.Up {
				continue
			}
			u, err := url.Parse(strings.TrimSpace(rawURI))
			if err != nil || u.Host == "" || u.Port() == "" {
				continue
			}
			scheme := strings.ToLower(u.Scheme)
			if !allowed[scheme] {
				continue
			}
			if uptime(e.States) < minUptime {
				continue
			}
			base, err := BaseURI(rawURI)
			if err != nil || skip[base] || seen[base] {
				continue
			}
			seen[base] = true

			uri := strings.TrimSpace(rawURI)
			if key := strings.TrimSpace(e.Key); isHexKey(key) && !u.Query().Has("key") {
				at := strings.IndexByte(uri, '#')
				if at < 0 {
					at = len(uri)
				}
				sep := "?"
				if u.RawQuery != "" {
					sep = "&"
				}
				uri = uri[:at] + sep + "key=" + strings.ToLower(key) + uri[at:]
			}
			out = append(out, Entry{
				URI:     uri,
				Country: country,
				Host:    u.Hostname(),
				Port:    u.Port(),
			})
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].URI < out[j].URI })
	if maxCandidates > 0 && len(out) > maxCandidates {
		out = out[:maxCandidates]
	}
	return out, nil
}

// BaseURI is scheme://host:port, lowercased, with query and fragment removed.
func BaseURI(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if u.Scheme == "" || u.Hostname() == "" || u.Port() == "" {
		return "", fmt.Errorf("not a peer URI")
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return strings.ToLower(u.Scheme) + "://" + host + ":" + u.Port(), nil
}

func uptime(states string) float64 {
	if states == "" {
		return 0
	}
	rs := []rune(states)
	if len(rs) > 100 {
		rs = rs[len(rs)-100:]
	}
	up := 0
	for _, r := range rs {
		if r == '*' {
			up++
		}
	}
	return float64(up) / float64(len(rs))
}

func isHexKey(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func countryName(file string) string {
	s := strings.TrimSuffix(file, ".md")
	s = strings.ReplaceAll(s, "-", " ")
	s = strings.ReplaceAll(s, "_", " ")
	words := strings.Fields(s)
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

func writeFileAtomic(path string, data []byte) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".catalog-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
