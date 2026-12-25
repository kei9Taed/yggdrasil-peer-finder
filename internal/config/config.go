package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// Duration is a time.Duration that accepts either a Go duration string
// ("3s", "2m") or a number of seconds in JSON.
type Duration struct {
	time.Duration
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		v, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("invalid duration %q: %w", s, err)
		}
		d.Duration = v
		return nil
	}
	var secs float64
	if err := json.Unmarshal(b, &secs); err != nil {
		return fmt.Errorf("invalid duration: %w", err)
	}
	d.Duration = time.Duration(secs * float64(time.Second))
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.Duration.String())
}

// Config is the sidecar configuration. Defaults are applied before the file is
// decoded, so omitted fields keep their default values.
type Config struct {
	// Admin endpoint of the running yggdrasil node. Examples:
	//   unix:///run/yggdrasil/yggdrasil.sock
	//   tcp://127.0.0.1:9001
	Admin string `json:"admin"`

	// CatalogURLs are tried in order. The first successful download wins.
	CatalogURLs []string `json:"catalog_urls"`
	CacheFile   string   `json:"cache_file"`
	CacheMaxAge Duration `json:"cache_max_age"`
	HTTPTimeout Duration `json:"http_timeout"`

	StateFile string `json:"state_file"`

	// Schemes are the link schemes this yggdrasil build supports.
	Schemes []string `json:"schemes"`

	MinUptime     float64 `json:"min_uptime"`
	MaxCandidates int     `json:"max_candidates"`

	// Stage A: cheap TCP probes through the ISP.
	ATop       int      `json:"a_top"`
	AProbes    int      `json:"a_probes"`
	ATimeout   Duration `json:"a_timeout"`
	AWorkers   int      `json:"a_workers"`
	MaxLossPct float64  `json:"max_loss_pct"`

	// Stage B: real Yggdrasil links and tree ranking.
	LinkUpTimeout Duration `json:"link_up_timeout"`
	Settle        Duration `json:"settle"`
	TreeWait      Duration `json:"tree_wait"`

	// Decision thresholds.
	Hysteresis float64 `json:"hysteresis"`

	// TopN is how many best peers to keep connected after a pick. Values above
	// one enable a multi-peer set; one preserves the original single-peer mode.
	TopN int `json:"top_n"`

	// Runtime monitoring.
	CheckInterval  Duration `json:"check_interval"`
	FailoverDown   Duration `json:"failover_down"`
	FailoverMinGap Duration `json:"failover_min_gap"`
	RepickInterval Duration `json:"repick_interval"`

	// EnforceSingle removes every outbound link except the active peer after a
	// successful pick. Set false to let yggdrasil use several peers at once.
	EnforceSingle bool `json:"enforce_single"`

	DryRun  bool `json:"dry_run"`
	Verbose bool `json:"verbose"`
}

func Default() Config {
	return Config{
		Admin: "tcp://127.0.0.1:9001",
		CatalogURLs: []string{
			"https://publicpeers.neilalexander.dev/publicnodes.json",
			"https://peers.yggdrasil.link/publicnodes.json",
		},
		CacheFile:      "/var/lib/ygg-picker/publicnodes.json",
		CacheMaxAge:    Duration{7 * 24 * time.Hour},
		HTTPTimeout:    Duration{15 * time.Second},
		StateFile:      "/var/lib/ygg-picker/state.json",
		Schemes:        []string{"tls", "tcp"},
		MinUptime:      0.90,
		MaxCandidates:  500,
		ATop:           8,
		AProbes:        5,
		ATimeout:       Duration{3 * time.Second},
		AWorkers:       32,
		MaxLossPct:     40,
		LinkUpTimeout:  Duration{20 * time.Second},
		Settle:         Duration{2 * time.Second},
		TreeWait:       Duration{10 * time.Second},
		Hysteresis:     0.15,
		TopN:           1,
		CheckInterval:  Duration{10 * time.Second},
		FailoverDown:   Duration{2 * time.Minute},
		FailoverMinGap: Duration{10 * time.Minute},
		RepickInterval: Duration{6 * time.Hour},
		EnforceSingle:  true,
	}
}

func Load(path string) (Config, error) {
	cfg := Default()
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return cfg, err
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			return cfg, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (c *Config) Validate() error {
	if strings.TrimSpace(c.Admin) == "" {
		return fmt.Errorf("admin endpoint is empty")
	}
	if len(c.CatalogURLs) == 0 {
		return fmt.Errorf("no catalog_urls configured")
	}
	if c.ATop <= 0 {
		return fmt.Errorf("a_top must be > 0")
	}
	if c.AProbes < 3 {
		return fmt.Errorf("a_probes must be >= 3 (need at least 3 successful connects)")
	}
	if c.AWorkers <= 0 {
		return fmt.Errorf("a_workers must be > 0")
	}
	if c.MaxCandidates <= 0 {
		return fmt.Errorf("max_candidates must be > 0")
	}
	if c.Hysteresis < 0 || c.Hysteresis >= 1 {
		return fmt.Errorf("hysteresis must be in [0,1)")
	}
	if c.TopN <= 0 {
		return fmt.Errorf("top_n must be > 0")
	}
	if c.TopN > c.ATop {
		return fmt.Errorf("top_n must be <= a_top (%d)", c.ATop)
	}
	if c.ATimeout.Duration <= 0 || c.HTTPTimeout.Duration <= 0 {
		return fmt.Errorf("a_timeout and http_timeout must be > 0")
	}
	if c.LinkUpTimeout.Duration <= 0 {
		return fmt.Errorf("link_up_timeout must be > 0")
	}
	if c.Settle.Duration < 0 || c.TreeWait.Duration < 0 {
		return fmt.Errorf("settle and tree_wait must be >= 0")
	}
	if c.CheckInterval.Duration <= 0 {
		return fmt.Errorf("check_interval must be > 0")
	}
	if c.FailoverDown.Duration <= 0 {
		return fmt.Errorf("failover_down must be > 0")
	}
	if c.FailoverMinGap.Duration < 0 {
		return fmt.Errorf("failover_min_gap must be >= 0")
	}
	if c.MaxLossPct < 0 || c.MaxLossPct > 100 {
		return fmt.Errorf("max_loss_pct must be in [0,100]")
	}
	if c.MinUptime < 0 || c.MinUptime > 1 {
		return fmt.Errorf("min_uptime must be in [0,1]")
	}
	if len(c.Schemes) == 0 {
		return fmt.Errorf("schemes is empty")
	}
	for i := range c.Schemes {
		s := strings.ToLower(strings.TrimSpace(c.Schemes[i]))
		if s != "tcp" && s != "tls" {
			return fmt.Errorf("scheme %q is not supported by this picker (stage A probes TCP; use tcp/tls)", s)
		}
		c.Schemes[i] = s
	}
	return nil
}
