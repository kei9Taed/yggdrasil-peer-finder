package picker

import (
	"context"
	"fmt"
	"log"
	"math"
	"net"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"yggpicker/internal/admin"
	"yggpicker/internal/catalog"
	"yggpicker/internal/config"
)

type Picker struct {
	cfg    config.Config
	admin  *admin.Client
	log    *log.Logger
	pickMu sync.Mutex
}

func New(cfg config.Config, logger *log.Logger) *Picker {
	return &Picker{
		cfg:   cfg,
		admin: admin.New(cfg.Admin, 5*time.Second),
		log:   logger,
	}
}

func (p *Picker) logf(format string, args ...any) {
	p.log.Printf(format, args...)
}

func (p *Picker) debugf(format string, args ...any) {
	if p.cfg.Verbose {
		p.log.Printf(format, args...)
	}
}

// Row is one stage-B result, suitable for JSON or a table.
type Row struct {
	URI       string   `json:"uri"`
	Host      string   `json:"host"`
	Country   string   `json:"country"`
	LatencyMS float64  `json:"latencyMs"`
	Depth     *int     `json:"depth,omitempty"`
	Score     *float64 `json:"score,omitempty"`
	Usable    bool     `json:"usable"`
	Reason    string   `json:"reason,omitempty"`
	IP        net.IP   `json:"-"`
}

type Result struct {
	Verdict      string   `json:"verdict"`
	Switch       string   `json:"switch,omitempty"`
	Gain         *int     `json:"gain,omitempty"`
	Backup       string   `json:"backup,omitempty"`
	CurrentScore *float64 `json:"currentScore,omitempty"`
	Rows         []Row    `json:"rows"`
	Main         string   `json:"main,omitempty"`
	Selected     []string `json:"selected,omitempty"`
	DryRun       bool     `json:"dryRun,omitempty"`
}

// Run downloads the catalog, probes it, and ranks real Yggdrasil links.
// With DryRun it stops after stage A.
func (p *Picker) Run(ctx context.Context, enabled, disabled []string) (*Result, error) {
	skip := make(map[string]bool)
	// The backup is deliberately parked and must not compete as a candidate.
	for _, u := range disabled {
		if base, err := catalog.BaseURI(u); err == nil {
			skip[base] = true
		}
	}

	var (
		existing   []admin.Peer
		currentURI string
		currentSet []string
	)

	if p.cfg.DryRun {
		currentURI = firstNonEmpty(enabled)
		for _, u := range enabled {
			if base, err := catalog.BaseURI(u); err == nil {
				skip[base] = true
			}
		}
	} else {
		var err error
		existing, err = p.admin.GetPeers(ctx)
		if err != nil {
			return nil, fmt.Errorf("getPeers: %w", err)
		}
		existingBases := make(map[string]bool)
		for _, peer := range existing {
			if peer.Inbound {
				continue
			}
			if base, err := catalog.BaseURI(peer.URI); err == nil {
				existingBases[base] = true
				skip[base] = true
				if currentURI == "" && peer.Up {
					currentURI = peer.URI
				}
				if peer.Up {
					currentSet = append(currentSet, peer.URI)
				}
			}
		}
		if len(enabled) > 0 {
			if want, err := catalog.BaseURI(enabled[0]); err == nil && existingBases[want] {
				currentURI = enabled[0]
			}
		}
	}

	data, err := catalog.Fetch(ctx, p.cfg.CatalogURLs, p.cfg.CacheFile,
		p.cfg.CacheMaxAge.Duration, p.cfg.HTTPTimeout.Duration)
	if err != nil {
		return nil, err
	}
	entries, err := catalog.Parse(data, p.cfg.Schemes, p.cfg.MinUptime,
		p.cfg.MaxCandidates, skip)
	if err != nil {
		return nil, err
	}
	p.logf("catalog: %d candidates after filters", len(entries))

	top := p.StageA(ctx, entries)
	if len(top) == 0 {
		return &Result{Verdict: "none_passed", Main: currentURI, DryRun: p.cfg.DryRun}, nil
	}
	for _, c := range top {
		p.debugf("stage A: %s score %.1f p50 %.1fms p95 %.1fms loss %.0f%%",
			c.URI, c.Score, c.P50, c.P95, c.LossPct)
	}

	if p.cfg.DryRun {
		rows := make([]Row, 0, len(top))
		for _, c := range top {
			sc := c.Score
			rows = append(rows, Row{
				URI: c.URI, Host: c.Host, Country: c.Country,
				LatencyMS: c.P50, Score: &sc, Usable: true, IP: c.IP,
			})
		}
		return &Result{Verdict: "dry_run", Rows: rows, DryRun: true}, nil
	}

	return p.stageB(ctx, top, existing, currentURI, currentSet)
}

func (p *Picker) stageB(ctx context.Context, top []Cand, existing []admin.Peer, currentURI string, currentSet []string) (*Result, error) {
	existingByBase := make(map[string]admin.Peer)
	for _, peer := range existing {
		if peer.Inbound {
			continue
		}
		if base, err := catalog.BaseURI(peer.URI); err == nil {
			existingByBase[base] = peer
		}
	}

	currentBases := make(map[string]bool)
	if currentURI != "" {
		if base, err := catalog.BaseURI(currentURI); err == nil {
			currentBases[base] = true
		}
	}

	added := make(map[string]string) // base -> full URI
	keep := make(map[string]bool)
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		for base, uri := range added {
			if keep[base] {
				continue
			}
			if err := p.admin.RemovePeer(cleanupCtx, uri); err != nil {
				p.debugf("cleanup: remove %s: %v", uri, err)
			}
		}
	}()

	for _, c := range top {
		base, err := catalog.BaseURI(c.URI)
		if err != nil {
			continue
		}
		if peer, ok := existingByBase[base]; ok && peer.Up {
			// Already connected; it is included in the ranking below.
			continue
		} else if ok {
			// Configured but down. Remove and re-add to force an immediate
			// reconnect instead of waiting for yggdrasil's retry timer.
			p.debugf("stage B: %s already configured but down; reconnecting", c.URI)
			_ = p.admin.RemovePeer(ctx, peer.URI)
		}
		if err := p.admin.AddPeer(ctx, c.URI); err != nil {
			p.debugf("stage B: add %s: %v", c.URI, err)
			continue
		}
		added[base] = c.URI
	}
	p.logf("stage B: added %d probe links", len(added))

	links, err := p.waitForLinks(ctx, top)
	if err != nil {
		return nil, err
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(p.cfg.Settle.Duration):
	}

	links, tree, err := p.waitForTree(ctx, top, currentBases, links)
	if err != nil {
		return nil, err
	}

	rows, current := p.rank(top, links, tree, currentBases, currentURI)
	verdict, switchURI, gain := decide(current, rows, p.cfg.Hysteresis)

	// On a switch, take the N best rows. When keeping the current peer, preserve
	// the already-connected set; rebuilding it on every re-pick would needlessly
	// flap long-lived sessions (SSH, TCP tunnels, etc.).
	selected := currentSet
	mainURI := currentURI
	if switchURI != "" {
		selected = topNURIs(rows, p.cfg.TopN)
		if len(selected) > 0 {
			mainURI = selected[0]
		} else {
			mainURI = switchURI
		}
	} else if p.cfg.TopN <= 1 && p.cfg.EnforceSingle && mainURI != "" {
		selected = []string{mainURI}
	}
	for _, uri := range selected {
		if base, err := catalog.BaseURI(uri); err == nil {
			keep[base] = true
		}
	}

	mainIP := p.mainIPFor(ctx, mainURI, rows, links)
	backup := pickBackup(rows, selected, mainIP)

	res := &Result{
		Verdict:      verdict,
		Switch:       switchURI,
		Gain:         gain,
		Backup:       backup,
		CurrentScore: finitePtr(current),
		Rows:         rows,
		Main:         mainURI,
		Selected:     selected,
	}
	p.logf("pick: verdict=%s switch=%q backup=%q selected=%d", res.Verdict, res.Switch, res.Backup, len(res.Selected))
	return res, nil
}

func (p *Picker) waitForLinks(ctx context.Context, top []Cand) ([]admin.Peer, error) {
	want := make(map[string]bool, len(top))
	for _, c := range top {
		if base, err := catalog.BaseURI(c.URI); err == nil {
			want[base] = true
		}
	}

	deadline := time.Now().Add(p.cfg.LinkUpTimeout.Duration)
	var last []admin.Peer
	var lastErr error
	for {
		links, err := p.admin.GetPeers(ctx)
		if err == nil {
			last = links
			up := 0
			for _, peer := range links {
				if !peer.Up || peer.Inbound {
					continue
				}
				if base, err := catalog.BaseURI(peer.URI); err == nil && want[base] {
					up++
				}
			}
			p.logf("stage B: %d/%d links up", up, len(want))
			if up >= len(want) {
				return links, nil
			}
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			if last == nil {
				return nil, fmt.Errorf("wait for links: %w", lastErr)
			}
			return last, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (p *Picker) waitForTree(ctx context.Context, top []Cand, currentBases map[string]bool, links []admin.Peer) ([]admin.Peer, map[string]string, error) {
	want := make(map[string]bool, len(top)+len(currentBases))
	for _, c := range top {
		if base, err := catalog.BaseURI(c.URI); err == nil {
			want[base] = true
		}
	}
	for base := range currentBases {
		want[base] = true
	}

	deadline := time.Now().Add(p.cfg.TreeWait.Duration)
	var lastTree map[string]string
	var lastErr error
	for {
		currentLinks, err := p.admin.GetPeers(ctx)
		if err != nil {
			lastErr = err
		} else {
			treeEntries, treeErr := p.admin.GetTree(ctx)
			if treeErr != nil {
				lastErr = treeErr
			} else {
				tree := make(map[string]string, len(treeEntries))
				for _, e := range treeEntries {
					tree[strings.ToLower(e.PublicKey)] = strings.ToLower(e.Parent)
				}
				lastTree = tree
				pending := 0
				for _, peer := range currentLinks {
					if !peer.Up || peer.Inbound || peer.PublicKey == "" {
						continue
					}
					base, err := catalog.BaseURI(peer.URI)
					if err != nil || !want[base] {
						continue
					}
					if _, _, ok := treeInfo(tree, strings.ToLower(peer.PublicKey)); !ok {
						pending++
					}
				}
				if pending == 0 {
					return currentLinks, tree, nil
				}
				p.logf("stage B: waiting for tree ancestry (%d pending)", pending)
			}
		}
		if time.Now().After(deadline) {
			if lastTree == nil {
				if lastErr != nil {
					p.logf("stage B: tree unavailable: %v", lastErr)
				}
				lastTree = map[string]string{}
			}
			return links, lastTree, nil
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (p *Picker) rank(top []Cand, links []admin.Peer, tree map[string]string, currentBases map[string]bool, currentURI string) ([]Row, float64) {
	wanted := make(map[string]bool, len(top)+len(currentBases))
	for _, c := range top {
		if base, err := catalog.BaseURI(c.URI); err == nil {
			wanted[base] = true
		}
	}
	for base := range currentBases {
		wanted[base] = true
	}

	byBase := make(map[string]admin.Peer)
	for _, peer := range links {
		if !peer.Up || peer.Inbound {
			continue
		}
		if base, err := catalog.BaseURI(peer.URI); err == nil && wanted[base] {
			byBase[base] = peer
		}
	}

	type probe struct {
		coreMS float64
		root   string
		depth  int
		has    bool
	}
	probes := make(map[string]probe)
	roots := make([]string, 0, len(byBase))
	for base, peer := range byBase {
		if peer.PublicKey == "" {
			continue
		}
		pr := probe{}
		if peer.Latency > 0 {
			pr.coreMS = float64(peer.Latency) / float64(time.Millisecond)
		}
		if root, depth, ok := treeInfo(tree, strings.ToLower(peer.PublicKey)); ok {
			pr.root, pr.depth, pr.has = root, depth, true
			roots = append(roots, root)
		}
		probes[base] = pr
	}

	currentRoot := ""
	if base, err := catalog.BaseURI(currentURI); err == nil {
		if pr, ok := probes[base]; ok && pr.has {
			currentRoot = pr.root
		}
	}
	root := networkRoot(roots, currentRoot)

	rows := make([]Row, 0, len(top))
	for _, c := range top {
		base, err := catalog.BaseURI(c.URI)
		if err != nil {
			continue
		}
		row := Row{URI: c.URI, Host: c.Host, Country: c.Country, IP: c.IP}
		pr, ok := probes[base]
		if !ok {
			row.Reason = "no_link"
			rows = append(rows, row)
			continue
		}
		row.LatencyMS = pr.coreMS
		if pr.has {
			d := pr.depth
			row.Depth = &d
		}
		switch {
		case !pr.has:
			row.Reason = "no_tree"
		case pr.coreMS <= 0:
			row.Reason = "no_latency"
		case root != "" && pr.root != root:
			row.Reason = "other_network"
		default:
			sc := pr.coreMS * float64(pr.depth+1)
			row.Score = &sc
			row.Usable = true
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		si, sj := scoreOf(rows[i]), scoreOf(rows[j])
		if si == sj {
			return rows[i].URI < rows[j].URI
		}
		return si < sj
	})

	current := math.Inf(1)
	for base := range currentBases {
		if pr, ok := probes[base]; ok && pr.coreMS > 0 && pr.has && (root == "" || pr.root == root) {
			sc := pr.coreMS * float64(pr.depth+1)
			if sc < current {
				current = sc
			}
		}
	}
	return rows, current
}

func scoreOf(r Row) float64 {
	if r.Score == nil {
		return math.Inf(1)
	}
	return *r.Score
}

func decide(current float64, rows []Row, hysteresis float64) (string, string, *int) {
	var best *Row
	for i := range rows {
		if rows[i].Usable && rows[i].Score != nil {
			best = &rows[i]
			break
		}
	}
	if best == nil {
		return "none_passed", "", nil
	}
	bs := *best.Score
	switch {
	case math.IsInf(current, 1):
		return "switch", best.URI, nil
	case bs >= current:
		return "current_best", "", nil
	case bs > current*(1-hysteresis):
		return "small_gain", "", nil
	default:
		g := int(math.Round((1 - bs/current) * 100))
		return "switch", best.URI, &g
	}
}

func networkRoot(roots []string, current string) string {
	if len(roots) == 0 {
		return ""
	}
	counts := make(map[string]int)
	for _, r := range roots {
		counts[r]++
	}
	best, bestCount := "", -1
	for root, count := range counts {
		switch {
		case count > bestCount:
			best, bestCount = root, count
		case count == bestCount:
			if root == current && best != current {
				best = root
			} else if root != current && best != current && root < best {
				best = root
			}
		}
	}
	return best
}

func treeInfo(tree map[string]string, key string) (root string, depth int, ok bool) {
	if key == "" {
		return "", 0, false
	}
	next := key
	for depth = 0; depth <= len(tree); depth++ {
		parent, found := tree[next]
		if !found {
			return "", 0, false
		}
		if parent == next {
			return next, depth, true
		}
		next = parent
	}
	return "", 0, false
}

func (p *Picker) mainIPFor(ctx context.Context, mainURI string, rows []Row, links []admin.Peer) net.IP {
	for _, r := range rows {
		if r.URI == mainURI && r.IP != nil {
			return r.IP
		}
	}
	// The current peer is usually not in the stage-A rows, so resolve its
	// internet-side host. peer.IPAddress is the Yggdrasil address, not the
	// ISP address needed for /24 or /48 diversity checks.
	u, err := url.Parse(mainURI)
	if err != nil || u.Hostname() == "" || u.Port() == "" {
		return nil
	}
	ip, err := resolveIP(ctx, u.Hostname(), u.Port())
	if err != nil {
		return nil
	}
	return ip
}

func topNURIs(rows []Row, n int) []string {
	if n <= 0 {
		n = 1
	}
	selected := make([]string, 0, n)
	for _, r := range rows {
		if !r.Usable || r.Score == nil {
			continue
		}
		selected = append(selected, r.URI)
		if len(selected) == n {
			break
		}
	}
	return selected
}

func pickBackup(rows []Row, selected []string, mainIP net.IP) string {
	if mainIP == nil {
		return ""
	}
	skip := make(map[string]bool, len(selected))
	for _, uri := range selected {
		if base, err := catalog.BaseURI(uri); err == nil {
			skip[base] = true
		}
	}
	for _, r := range rows {
		if !r.Usable || r.IP == nil {
			continue
		}
		base, err := catalog.BaseURI(r.URI)
		if err != nil || skip[base] {
			continue
		}
		if !sameNet(r.IP, mainIP) {
			return r.URI
		}
	}
	return ""
}

func finitePtr(v float64) *float64 {
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return nil
	}
	return &v
}

func firstNonEmpty(items []string) string {
	for _, s := range items {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// Apply stores the pick and enforces the selected peer set. top_n > 1 keeps
// the N selected links; enforce_single is the legacy top_n=1 pruning switch.
func (p *Picker) Apply(ctx context.Context, res *Result, st *State, enforceSingle bool) error {
	if res.Main != "" {
		st.Main = res.Main
	}
	st.Backup = res.Backup

	desired := append([]string(nil), res.Selected...)
	if len(desired) == 0 {
		desired = append(desired, st.Peers...)
	}
	if len(desired) == 0 && res.Main != "" {
		desired = []string{res.Main}
	}
	desired = uniquePeerURIs(desired)

	for _, uri := range desired {
		if err := p.admin.AddPeer(ctx, uri); err != nil {
			p.debugf("apply: add %s: %v", uri, err)
		}
	}
	st.Peers = desired
	st.LastPick = time.Now().UTC()
	st.LastVerdict = res.Verdict
	if err := st.Save(p.cfg.StateFile); err != nil {
		return fmt.Errorf("save state: %w", err)
	}

	if !(p.cfg.TopN > 1 || enforceSingle) || len(desired) == 0 {
		return nil
	}
	want := make(map[string]bool, len(desired))
	for _, uri := range desired {
		if base, err := catalog.BaseURI(uri); err == nil {
			want[base] = true
		}
	}
	links, err := p.admin.GetPeers(ctx)
	if err != nil {
		return fmt.Errorf("getPeers for cleanup: %w", err)
	}
	for _, peer := range links {
		if peer.Inbound {
			continue
		}
		base, err := catalog.BaseURI(peer.URI)
		if err != nil || want[base] {
			continue
		}
		if err := p.admin.RemovePeer(ctx, peer.URI); err != nil {
			p.debugf("apply: remove %s: %v", peer.URI, err)
		}
	}
	return nil
}

func uniquePeerURIs(uris []string) []string {
	seen := make(map[string]bool, len(uris))
	out := make([]string, 0, len(uris))
	for _, uri := range uris {
		if uri == "" {
			continue
		}
		base, err := catalog.BaseURI(uri)
		if err != nil {
			continue
		}
		if seen[base] {
			continue
		}
		seen[base] = true
		out = append(out, uri)
	}
	return out
}

func (p *Picker) Admin() *admin.Client  { return p.admin }
func (p *Picker) Config() config.Config { return p.cfg }
