package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/deskready"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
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
	fs.String("log-level", "info", "log level (a global flag; desk check logs nothing)")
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
	paths := config.DefaultPaths(*home)
	cfg, err := config.Load(paths.ConfigFile())
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	var pluginEnv map[string]string
	e.Policy, pluginEnv = computerPolicy(cfg)
	if len(pluginEnv) > 0 { // the plugin sees its own env entries over the Link's, so the check reads them the same way
		base := e.Getenv
		e.Getenv = func(k string) string {
			if v, ok := pluginEnv[k]; ok {
				return v
			}
			return base(k)
		}
	}
	// A latched stop (or a corrupt latch file, which counts as latched) holds the computer plugin at observe. Opening
	// the latch only reads it.
	if l, _ := safety.OpenLatch(paths.LatchFile()); l != nil {
		st := l.State()
		e.Policy.Stopped = st.Stopped() || st.Computer
	}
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

// computerPolicy reads the computer plugin's entry the way the plugin reads its own config (plugins/computer
// _configure): level defaults to observe, allow_desk and allow_input are on unless they are false, and a level or a
// desk_isolation it would refuse leaves it offering nothing. It also returns the plugin's own env entries.
func computerPolicy(cfg *config.Config) (deskready.Policy, map[string]string) {
	p := deskready.Policy{Plugin: deskready.PluginMissing}
	for _, pc := range cfg.Plugins {
		if pc.Name != "computer" && pc.Name != "computer.py" {
			continue
		}
		if pc.Disabled {
			p.Plugin = deskready.PluginDisabled
			continue
		}
		p = deskready.Policy{Plugin: deskready.PluginOn, AllowDesk: pc.Config["allow_desk"] != false,
			AllowInput: pc.Config["allow_input"] != false}
		level, ok := pluginWord(pc.Config["level"], "observe")
		switch {
		case !ok || !slices.Contains([]string{"observe", "ask", "trusted", "full"}, level):
			p.Plugin, p.Problem = deskready.PluginInvalid, "level is one of observe, ask, trusted, full"
		default:
			p.Level = level
		}
		switch iso, ok := pluginWord(pc.Config["desk_isolation"], "none"); {
		case p.Plugin == deskready.PluginInvalid:
		case !ok || iso != "none" && iso != "sandbox":
			p.Plugin, p.Problem = deskready.PluginInvalid, "desk_isolation is none or sandbox"
		case iso == "sandbox":
			p.Shared = true
		}
		return p, pc.Env
	}
	return p, nil
}

// pluginWord is str(config.get(key) or fallback).strip().lower() for a string value: an unset, null or empty value
// is the fallback (so are false and 0, which Python reads as empty); ok is false for any other value, which the plugin
// refuses.
func pluginWord(v any, fallback string) (string, bool) {
	switch w := v.(type) {
	case nil:
		return fallback, true
	case string:
		if w == "" {
			return fallback, true
		}
		return strings.ToLower(strings.TrimSpace(w)), true
	case bool:
		return fallback, !w
	case float64:
		return fallback, w == 0
	}
	return "", false
}

// leadingGlobals is the index of the first argument after the global flags (--home DIR, --log-level LVL, or their
// =VALUE forms) at the start of args.
func leadingGlobals(args []string) int {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		name, _, inline := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(args[i], "-"), "-"), "=")
		if name != "home" && name != "log-level" {
			return i
		}
		i++
		if !inline {
			i++ // its value
		}
	}
	return min(i, len(args))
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
	} else {
		fmt.Fprintln(w, "  First:    none: the Link's config offers no route now")
	}
	fmt.Fprintln(w)
	for _, rt := range r.Routes {
		fmt.Fprintf(w, "  %-8s %-12s %s\n", rt.Name, rt.State, rt.What)
		// What the computer itself has, apart from what the Link's config allows.
		if rt.Machine != "" && rt.Machine != rt.State && rt.Name != "greeter" {
			fmt.Fprintf(w, "  %-8s %-12s this computer: %s\n", "", "", rt.Machine)
		}
		if rt.Access != "" {
			fmt.Fprintf(w, "  %-8s %-12s %s\n", "", "", rt.Access)
		}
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
		if rt.Policy != "" {
			fmt.Fprintf(w, "  %-8s %-12s %s\n", "", "", rt.Policy)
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
