package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/deskready"
)

const deskUsage = `usage: openvibe-link desk check [--json] [--home DIR]
    which desk routes this computer can offer an agent, and what each still needs (read-only: changes nothing)
`

// deskEnv is what `desk check` reads; tests replace it.
var deskEnv = func() deskready.Env {
	return deskready.Env{GOOS: runtime.GOOS, Getenv: os.Getenv,
		LookPath: func(n string) bool { _, err := exec.LookPath(n); return err == nil }}
}

// cmdDesk is `openvibe-link desk check`: a read-only report of the private workspace, the person's own screen and the
// login screen. It runs nothing, installs nothing and writes nothing.
func cmdDesk(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("desk", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, deskUsage) }
	home := fs.String("home", "", "config and state directory")
	asJSON := fs.Bool("json", false, "print JSON")
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return 2
		}
		if args = fs.Args(); len(args) == 0 {
			break
		}
		positional, args = append(positional, args[0]), args[1:]
	}
	if len(positional) != 1 || positional[0] != "check" {
		fs.Usage()
		return 2
	}
	e := deskEnv()
	cfg, err := config.Load(config.DefaultPaths(*home).ConfigFile())
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	e.Computer = computerState(cfg)
	r := deskready.Check(e)
	if *asJSON {
		if err := json.NewEncoder(stdout).Encode(r); err != nil {
			return 1
		}
		return 0
	}
	printDeskReport(stdout, r)
	return 0
}

// computerState is "on", "desk off" (allow_desk: false) or "" (no computer plugin, or it is disabled).
func computerState(cfg *config.Config) string {
	for _, p := range cfg.Plugins {
		if p.Disabled || p.Name != "computer" && p.Name != "computer.py" {
			continue
		}
		if on, ok := p.Config["allow_desk"].(bool); ok && !on {
			return "desk off"
		}
		return "on"
	}
	return ""
}

func printDeskReport(w io.Writer, r deskready.Report) {
	fmt.Fprintln(w, "Desk routes on this computer (read-only: nothing was changed)")
	if !r.Supported {
		for _, s := range r.Setup {
			fmt.Fprintln(w, "  "+s)
		}
		return
	}
	switch {
	case r.Desktop == "" && r.Session == "none":
		fmt.Fprintln(w, "  Session:  no graphical session")
	case r.Compositor != "":
		fmt.Fprintf(w, "  Session:  %s (%s, compositor %s)\n", r.Desktop, r.Session, r.Compositor)
	default:
		fmt.Fprintf(w, "  Session:  %s (%s)\n", orUnknown(r.Desktop), r.Session)
	}
	if r.First != "" {
		fmt.Fprintf(w, "  First:    %s\n", r.First)
	}
	fmt.Fprintln(w)
	for _, rt := range r.Routes {
		fmt.Fprintf(w, "  %-8s %-12s %s\n", rt.Name, rt.State, rt.What)
		var parts []string
		for _, kv := range [][2]string{{"capture", rt.Capture}, {"input", rt.Input}, {"window manager", rt.WM}} {
			if kv[1] != "" {
				parts = append(parts, kv[0]+": "+kv[1])
			}
		}
		if len(rt.Install) > 0 {
			parts = append(parts, "missing: "+strings.Join(rt.Install, ", "))
		}
		if len(parts) > 0 {
			fmt.Fprintf(w, "  %-8s %-12s %s\n", "", "", strings.Join(parts, "  "))
		}
		if rt.Why != "" {
			fmt.Fprintf(w, "  %-8s %-12s %s\n", "", "", rt.Why)
		}
	}
	if len(r.Setup) > 0 {
		fmt.Fprintln(w, "\nTo set up:")
		for _, s := range r.Setup {
			fmt.Fprintln(w, "  "+s)
		}
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown desktop"
	}
	return s
}
