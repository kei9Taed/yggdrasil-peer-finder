package picker

import (
	"context"
	"fmt"
	"strings"
	"time"

	"yggpicker/internal/admin"
	"yggpicker/internal/catalog"
)

// Pick runs one full selection and applies it to the running node.
func (p *Picker) Pick(ctx context.Context, st *State) (*Result, error) {
	p.pickMu.Lock()
	defer p.pickMu.Unlock()

	// State lives outside yggdrasil.conf. After a yggdrasil restart the chosen
	// peers may not be in the runtime peer list anymore, so put them back before
	// using the current main peer as the benchmark.
	restore := append([]string(nil), st.Peers...)
	if len(restore) == 0 && st.Main != "" {
		restore = []string{st.Main}
	}
	for _, uri := range uniquePeerURIs(restore) {
		if links, err := p.admin.GetPeers(ctx); err == nil && !hasOutbound(links, uri) {
			if err := p.admin.AddPeer(ctx, uri); err != nil {
				p.debugf("pick: re-add peer %s: %v", uri, err)
			}
		}
	}

	res, err := p.Run(ctx, []string{st.Main}, []string{st.Backup})
	if err != nil {
		return nil, err
	}
	if res.Main == "" {
		return res, nil
	}
	if res.Verdict == "none_passed" && res.Backup == "" {
		// A failed catalog/probe run must not erase a standby that may still
		// be useful when the main peer goes down.
		res.Backup = st.Backup
	}
	if err := p.Apply(ctx, res, st, p.cfg.EnforceSingle); err != nil {
		return res, err
	}
	return res, nil
}

// Daemon keeps the selected peer alive and fails over to the standby after a
// sustained outage. It also re-picks periodically when RepickInterval > 0.
func (p *Picker) Daemon(ctx context.Context, st *State) error {
	p.logf("daemon: admin=%s state=%s", p.cfg.Admin, p.cfg.StateFile)
	if _, err := p.Pick(ctx, st); err != nil {
		p.logf("daemon: initial pick failed: %v", err)
	}

	var downSince time.Time
	check := time.NewTicker(p.cfg.CheckInterval.Duration)
	defer check.Stop()

	var repick *time.Ticker
	var repickC <-chan time.Time
	if p.cfg.RepickInterval.Duration > 0 {
		repick = time.NewTicker(p.cfg.RepickInterval.Duration)
		defer repick.Stop()
		repickC = repick.C
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-check.C:
			p.checkAndFailover(ctx, st, &downSince)
		case <-repickC:
			p.logf("daemon: scheduled re-pick")
			if _, err := p.Pick(ctx, st); err != nil {
				p.logf("daemon: scheduled pick failed: %v", err)
			}
			downSince = time.Time{}
		}
	}
}

func (p *Picker) checkAndFailover(ctx context.Context, st *State, downSince *time.Time) {
	if st.Main == "" {
		if _, err := p.Pick(ctx, st); err != nil {
			p.logf("monitor: pick failed: %v", err)
		}
		return
	}
	links, err := p.admin.GetPeers(ctx)
	if err != nil {
		p.logf("monitor: getPeers: %v", err)
		return
	}
	mainBase, err := catalog.BaseURI(st.Main)
	if err != nil {
		p.logf("monitor: bad main URI %q: %v", st.Main, err)
		return
	}
	up := false
	for _, peer := range links {
		if peer.Inbound || !peer.Up {
			continue
		}
		if base, err := catalog.BaseURI(peer.URI); err == nil && base == mainBase {
			up = true
			break
		}
	}
	if up {
		if !downSince.IsZero() {
			p.logf("monitor: main peer is back: %s", st.Main)
		}
		*downSince = time.Time{}
		return
	}

	now := time.Now()
	if downSince.IsZero() {
		*downSince = now
		p.logf("monitor: main peer is down: %s", st.Main)
	}
	if now.Sub(*downSince) < p.cfg.FailoverDown.Duration {
		return
	}
	if !st.LastFailover.IsZero() && now.Sub(st.LastFailover) < p.cfg.FailoverMinGap.Duration {
		p.logf("monitor: failover throttled (last %s ago)", now.Sub(st.LastFailover).Round(time.Second))
		return
	}
	if st.Backup == "" {
		p.logf("monitor: main down for %s, no backup — re-picking",
			now.Sub(*downSince).Round(time.Second))
		if _, err := p.Pick(ctx, st); err == nil {
			*downSince = time.Time{}
		}
		return
	}

	p.logf("monitor: main down for %s — trying backup %s",
		now.Sub(*downSince).Round(time.Second), st.Backup)
	if err := p.admin.AddPeer(ctx, st.Backup); err != nil {
		p.logf("monitor: add backup: %v", err)
	}
	if !p.waitPeerUp(ctx, st.Backup, p.cfg.LinkUpTimeout.Duration) {
		p.logf("monitor: backup did not come up — re-picking")
		if _, err := p.Pick(ctx, st); err == nil {
			*downSince = time.Time{}
		}
		return
	}

	oldMain := st.Main
	newMain := st.Backup
	apply := &Result{
		Verdict:  "failover",
		Main:     newMain,
		Backup:   oldMain,
		Selected: replacePeerURI(st.Peers, oldMain, newMain),
	}
	st.LastFailover = now
	if err := p.Apply(ctx, apply, st, p.cfg.EnforceSingle); err != nil {
		p.logf("monitor: apply failover: %v", err)
		return
	}
	*downSince = time.Time{}
	p.logf("monitor: failover complete: %s -> %s", oldMain, newMain)
}

func replacePeerURI(peers []string, oldURI, newURI string) []string {
	if len(peers) == 0 {
		return []string{newURI}
	}
	out := append([]string(nil), peers...)
	oldBase, oldErr := catalog.BaseURI(oldURI)
	for i, uri := range out {
		base, err := catalog.BaseURI(uri)
		if oldErr == nil && err == nil && base == oldBase {
			out[i] = newURI
			return uniquePeerURIs(out)
		}
	}
	return uniquePeerURIs(append(out, newURI))
}

func hasOutbound(links []admin.Peer, uri string) bool {
	want, err := catalog.BaseURI(uri)
	if err != nil {
		return false
	}
	for _, peer := range links {
		if peer.Inbound {
			continue
		}
		if base, err := catalog.BaseURI(peer.URI); err == nil && base == want {
			return true
		}
	}
	return false
}

func (p *Picker) waitPeerUp(ctx context.Context, uri string, timeout time.Duration) bool {
	want, err := catalog.BaseURI(uri)
	if err != nil {
		return false
	}
	deadline := time.Now().Add(timeout)
	for {
		links, err := p.admin.GetPeers(ctx)
		if err == nil {
			for _, peer := range links {
				if peer.Inbound || !peer.Up {
					continue
				}
				if base, err := catalog.BaseURI(peer.URI); err == nil && base == want {
					return true
				}
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// Status returns a human-readable snapshot of the current peer and state.
func (p *Picker) Status(ctx context.Context, st *State) (string, error) {
	links, err := p.admin.GetPeers(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "main:   %s\n", orDash(st.Main))
	fmt.Fprintf(&b, "backup: %s\n", orDash(st.Backup))
	selected := st.Peers
	if len(selected) == 0 && st.Main != "" {
		selected = []string{st.Main}
	}
	for _, uri := range selected {
		fmt.Fprintf(&b, "peer:   %s\n", uri)
	}
	fmt.Fprintf(&b, "last pick: %s (%s)\n", fmtTime(st.LastPick), orDash(st.LastVerdict))
	fmt.Fprintf(&b, "last failover: %s\n\n", fmtTime(st.LastFailover))
	for _, peer := range links {
		dir := "out"
		if peer.Inbound {
			dir = "in"
		}
		state := "down"
		if peer.Up {
			state = "up"
		}
		lat := "-"
		if peer.Latency > 0 {
			lat = fmt.Sprintf("%.1fms", float64(peer.Latency)/float64(time.Millisecond))
		}
		fmt.Fprintf(&b, "%-4s %-4s %-45s %-8s %s\n", dir, state, peer.URI, lat, peer.LastError)
	}
	return b.String(), nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format(time.RFC3339)
}
