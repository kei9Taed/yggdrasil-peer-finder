package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"

	"yggpicker/internal/config"
	"yggpicker/internal/picker"
)

var version = "1.0.0"

func main() {
	os.Exit(run())
}

func run() int {
	var (
		configPath = flag.String("config", "", "path to config.json (default: built-in defaults, or /etc/ygg-picker/config.json if present)")
		adminAddr  = flag.String("admin", "", "override admin endpoint (unix:///path or tcp://host:port)")
		statePath  = flag.String("state", "", "override state file path")
		dryRun     = flag.Bool("dry-run", false, "stage A only; do not touch the running node")
		once       = flag.Bool("once", false, "run one pick and exit (same as: pick)")
		asJSON     = flag.Bool("json", false, "print machine-readable JSON for pick/status")
		verbose    = flag.Bool("verbose", false, "verbose logging")
		showVer    = flag.Bool("version", false, "print version and exit")
	)
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, `ygg-picker — pick and monitor a Yggdrasil public peer

Usage:
  ygg-picker [flags] [run|pick|status]

Commands:
  run      run the daemon (default)
  pick     run one selection, apply it, print the result
  status   show the chosen peer and live link state

Flags:
`)
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVer {
		fmt.Println(version)
		return 0
	}

	cfgPath := *configPath
	if cfgPath == "" {
		if _, err := os.Stat("/etc/ygg-picker/config.json"); err == nil {
			cfgPath = "/etc/ygg-picker/config.json"
		}
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 2
	}
	if *adminAddr != "" {
		cfg.Admin = *adminAddr
	}
	if *statePath != "" {
		cfg.StateFile = *statePath
	}
	if *dryRun {
		cfg.DryRun = true
	}
	if *verbose {
		cfg.Verbose = true
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 2
	}

	logger := log.New(os.Stderr, "", log.LstdFlags)
	if !cfg.Verbose {
		logger.SetFlags(0)
	}
	p := picker.New(cfg, logger)

	st, err := picker.LoadState(cfg.StateFile)
	if err != nil {
		logger.Printf("state: %v", err)
		return 2
	}

	cmd := "run"
	if flag.NArg() > 0 {
		cmd = flag.Arg(0)
	}
	if *once {
		cmd = "pick"
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "pick":
		res, err := p.Pick(ctx, st)
		if err != nil {
			logger.Printf("pick: %v", err)
			return 1
		}
		if *asJSON {
			printJSON(res)
		} else {
			printResult(res)
		}
		return 0
	case "run":
		if err := p.Daemon(ctx, st); err != nil {
			logger.Printf("daemon: %v", err)
			return 1
		}
		return 0
	case "status":
		text, err := p.Status(ctx, st)
		if err != nil {
			logger.Printf("status: %v", err)
			return 1
		}
		if *asJSON {
			printJSON(map[string]any{
				"main":         st.Main,
				"backup":       st.Backup,
				"lastPick":     st.LastPick,
				"lastFailover": st.LastFailover,
				"lastVerdict":  st.LastVerdict,
				"peers":        text,
			})
		} else {
			fmt.Print(text)
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", cmd)
		flag.Usage()
		return 2
	}
}

func printJSON(v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "json: %v\n", err)
		return
	}
	fmt.Println(string(b))
}

func printResult(res *picker.Result) {
	fmt.Printf("verdict: %s", res.Verdict)
	if res.Gain != nil {
		fmt.Printf(" (gain %d%%)", *res.Gain)
	}
	fmt.Println()
	fmt.Printf("main:    %s\n", orDash(res.Main))
	fmt.Printf("switch:  %s\n", orDash(res.Switch))
	fmt.Printf("backup:  %s\n", orDash(res.Backup))
	if len(res.Selected) > 0 {
		fmt.Println("selected:")
		for _, uri := range res.Selected {
			fmt.Printf("  %s\n", uri)
		}
	}
	if res.CurrentScore != nil {
		fmt.Printf("current: %.1f\n", *res.CurrentScore)
	}
	if len(res.Rows) == 0 {
		return
	}
	fmt.Println()
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "URI\tCOUNTRY\tLATENCY\tDEPTH\tSCORE\tSTATUS")
	for _, row := range res.Rows {
		lat := "-"
		if row.LatencyMS > 0 {
			lat = fmt.Sprintf("%.1fms", row.LatencyMS)
		}
		depth := "-"
		if row.Depth != nil {
			depth = fmt.Sprintf("%d", *row.Depth)
		}
		score := "-"
		if row.Score != nil {
			score = fmt.Sprintf("%.1f", *row.Score)
		}
		status := "ok"
		if !row.Usable {
			status = row.Reason
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			row.URI, row.Country, lat, depth, score, status)
	}
	tw.Flush()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
