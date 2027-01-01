package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/deskready"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
	"github.com/OpenVibers/OpenVibe.Link/internal/service"
)

const deskUsage = `usage: openvibe-link desk check [--json] [--home DIR]
    which desk routes this computer can offer an agent, and what each still needs, whether the GPU (VA-API) can encode
    the live screen here, and which encoder screen.encoder asks for (changes nothing)
`

// deskEnv is what `desk check` reads; tests replace it.
var deskEnv = func() deskready.Env {
	return deskready.Env{GOOS: runtime.GOOS, Getenv: os.Getenv,
		LookPath: func(n string) bool { _, err := exec.LookPath(n); return err == nil }}
}

// deskServiceUnits are where the systemd unit of a Link installed as a system service is (openvibe-link install, and
// the installer's --computer); tests replace them.
var deskServiceUnits = []string{"/etc/systemd/system/" + service.Name + ".service",
	"/usr/lib/systemd/system/" + service.Name + ".service", "/lib/systemd/system/" + service.Name + ".service"}

// deskServicePath is the PATH systemd gives a system service whose unit sets none, as the Link's does.
var deskServicePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// vaapiDevice is the render node ov-desk opens for -encoder vaapi (its -vaapi-device default); tests replace it.
var vaapiDevice = "/dev/dri/renderD128"

// vaapiProbeTimeout bounds the test encode: a driver that hangs is "not available", never a check that waits forever.
var vaapiProbeTimeout = 15 * time.Second

// deskVAAPI is the GPU check `desk check` runs; the route tests replace it, so they never start a real ffmpeg.
var deskVAAPI = vaapiH264

// vaapiH264 encodes one small frame the way ov-desk's VA-API path does (ffmpeg's h264_vaapi on the render node,
// Constrained Baseline, no B frames), and answers nil only when that frame was encoded. Any failure is the reason.
func vaapiH264(ctx context.Context) error {
	if runtime.GOOS != "linux" {
		return errors.New("VA-API is for Linux")
	}
	f, err := os.OpenFile(vaapiDevice, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("no GPU render device: %w", err)
	}
	f.Close()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		return errors.New("ffmpeg is not installed; ov-desk needs it for the GPU")
	}
	ctx, cancel := context.WithTimeout(ctx, vaapiProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-nostdin", "-loglevel", "error",
		"-vaapi_device", vaapiDevice, "-f", "lavfi", "-i", "color=c=black:s=64x64:r=15:d=0.2",
		"-vf", "format=nv12,hwupload", "-c:v", "h264_vaapi", "-profile:v", "constrained_baseline", "-bf", "0",
		"-frames:v", "1", "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second // a child of ffmpeg holding stderr open does not hold the check
	err = cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("ffmpeg did not encode a test frame within %s", vaapiProbeTimeout)
	}
	if err != nil {
		why := strings.TrimSpace(stderr.String())
		if i := strings.LastIndexByte(why, '\n'); i >= 0 {
			why = why[i+1:]
		}
		if len(why) > 200 {
			why = why[:200]
		}
		if why == "" {
			why = err.Error()
		}
		return fmt.Errorf("ffmpeg could not encode a test frame: %s", why)
	}
	return nil
}

// deskVAAPIReport is the GPU part of `desk check --json`.
type deskVAAPIReport struct {
	Available bool   `json:"available"`
	Device    string `json:"device"`
	Reason    string `json:"reason,omitempty"` // why it is not available
}

// deskCheckReport is `desk check --json`: the desk routes (their fields at the top, as before) and the live screen's
// encoder: whether VA-API encoded a test frame, and what screen.encoder asks ov-desk for.
type deskCheckReport struct {
	deskready.Report
	VAAPI   deskVAAPIReport `json:"vaapi"`
	Encoder string          `json:"encoder"` // openh264 (the default) or vaapi
}

// cmdDesk is `openvibe-link desk check`: a report of the private workspace, the person's own screen and the login
// screen, then whether the GPU can encode the live screen here and which encoder this machine's screen.encoder setting
// asks ov-desk for. It installs nothing and writes nothing; the only program it starts is ffmpeg, for one test frame
// sent nowhere. A config that cannot be read is an error, not the default.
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
	vaapi := deskVAAPIReport{Device: vaapiDevice}
	if err := deskVAAPI(context.Background()); err != nil {
		vaapi.Reason = err.Error()
	} else {
		vaapi.Available = true
	}
	cfg, err := config.Load(paths.ConfigFile())
	if err != nil {
		if !*asJSON {
			printDeskVAAPI(stdout, vaapi)
			fmt.Fprintln(stdout, "Encoder:      unknown, the config could not be read")
		}
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	var pluginEnv map[string]string
	e.Policy, pluginEnv = computerPolicy(cfg)
	// The plugin runs with the Link's environment. A Link that runs as a system service (as the installer sets it up)
	// is not this shell: it never gets the session's display, and its PATH is systemd's, so the check does not read
	// those from here.
	if e.GOOS == "linux" && linkServiceRuns(paths) {
		e.Service = true
		shell := e.Getenv
		e.Getenv = func(k string) string {
			switch k {
			case "DISPLAY", "WAYLAND_DISPLAY", "XDG_SESSION_TYPE":
				return ""
			}
			return shell(k)
		}
	}
	if len(pluginEnv) > 0 { // the plugin sees its own env entries over the Link's, so the check reads them the same way
		base := e.Getenv
		e.Getenv = func(k string) string {
			if v, ok := pluginEnv[k]; ok {
				return v
			}
			return base(k)
		}
	}
	path, ok := pluginEnv["PATH"] // and it finds its programs on that PATH, not the Link's
	if !ok && e.Service {
		path, ok = deskServicePath, true
	}
	if ok {
		e.LookPath = func(n string) bool { return onPath(n, path) }
	}
	// A latched stop (or a corrupt latch file, which counts as latched) holds the computer plugin at observe. Opening
	// the latch only reads it.
	if l, _ := safety.OpenLatch(paths.LatchFile()); l != nil {
		st := l.State()
		e.Policy.Stopped = st.Stopped() || st.Computer
	}
	r := deskready.Check(e)
	encoder := deskEncoder(cfg)
	if *asJSON {
		if err := json.NewEncoder(stdout).Encode(deskCheckReport{Report: r, VAAPI: vaapi, Encoder: encoder}); err != nil {
			return 1
		}
		return 0
	}
	printDeskReport(stdout, r)
	fmt.Fprintln(stdout)
	printDeskVAAPI(stdout, vaapi)
	if encoder == "vaapi" {
		fmt.Fprintf(stdout, "Encoder:      vaapi (screen.encoder in %s); ov-desk uses OpenH264 where VA-API cannot run\n", paths.ConfigFile())
	} else {
		fmt.Fprintf(stdout, "Encoder:      openh264 (the default); to use the GPU, set \"screen\": {\"encoder\": \"vaapi\"} in %s and restart the Link\n", paths.ConfigFile())
	}
	return 0
}

// deskEncoder is the encoder `desk check` reports: vaapi when screen.encoder asks for it, else openh264. The restream
// sender encodes on the GPU exactly when this is vaapi.
func deskEncoder(cfg *config.Config) string {
	if cfg.Screen.Encoder == "vaapi" {
		return "vaapi"
	}
	return "openh264"
}

func printDeskVAAPI(w io.Writer, v deskVAAPIReport) {
	if v.Available {
		fmt.Fprintf(w, "VA-API H.264: available on %s\n", v.Device)
	} else {
		fmt.Fprintf(w, "VA-API H.264: not available (%s)\n", v.Reason)
	}
}

// linkServiceRuns says whether a Link installed as a system service runs with the config the check reads: its unit is
// there, and the --home on its ExecStart (none: the default directories) is the check's. A unit that cannot be read, or
// has no ExecStart, counts as one that does: the check then never claims this shell's session for the plugin.
func linkServiceRuns(paths config.Paths) bool {
	for _, unit := range deskServiceUnits {
		raw, err := os.ReadFile(unit)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return true
		}
		for _, line := range strings.Split(string(raw), "\n") {
			rest, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart=")
			if !ok {
				continue
			}
			home, args := "", unitArgs(rest)
			for i, a := range args {
				if a == "--home" && i+1 < len(args) {
					home = args[i+1]
				} else if v, ok := strings.CutPrefix(a, "--home="); ok {
					home = v
				}
			}
			theirs, _ := filepath.Abs(config.DefaultPaths(home).ConfigDir)
			ours, _ := filepath.Abs(paths.ConfigDir)
			return theirs == ours
		}
		return true
	}
	return false
}

// unitArgs splits a systemd ExecStart line the way kardianos/service writes it: the program, then each argument in
// double quotes (a quote inside one escaped as \").
func unitArgs(line string) []string {
	var args []string
	var cur strings.Builder
	quoted, escaped, in := false, false, false
	for _, c := range line {
		switch {
		case escaped:
			cur.WriteRune(c)
			escaped = false
		case quoted && c == '\\':
			escaped = true
		case c == '"':
			quoted, in = !quoted, true
		case !quoted && (c == ' ' || c == '\t'):
			if in {
				args = append(args, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(c)
			in = true
		}
	}
	if in {
		args = append(args, cur.String())
	}
	return args
}

// computerPolicy reads the computer plugin's entry the way the plugin reads its own config (plugins/computer
// _configure): level defaults to observe, allow_desk and allow_input are on unless they are false, and a config it
// would refuse at setup (any field computerConfigProblem names) leaves it offering nothing. It also returns the
// plugin's own env entries.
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
		if !ok || !slices.Contains([]string{"observe", "ask", "trusted", "full"}, level) {
			p.Plugin, p.Problem = deskready.PluginInvalid, "level is one of observe, ask, trusted, full"
			return p, pc.Env
		}
		p.Level = level
		if problem := computerConfigProblem(pc.Config, level); problem != "" {
			p.Plugin, p.Problem = deskready.PluginInvalid, problem
			return p, pc.Env
		}
		iso, _ := pluginWord(pc.Config["desk_isolation"], "none")
		p.Shared = iso == "sandbox"
		return p, pc.Env
	}
	return p, nil
}

// computerConfigProblem is the first field the computer plugin's _configure refuses (with its own words), or "".
// The plugin's SDK then sends no capabilities and its setup fails: it offers nothing at all, whatever the machine has.
// level is the plugin's level, already checked.
func computerConfigProblem(c map[string]any, level string) string {
	number := func(names ...string) string { // _int: unset or null is the default; a number (never a bool) is clamped
		for _, n := range names {
			switch c[n].(type) {
			case nil, float64:
			default:
				return n + " must be a number"
			}
		}
		return ""
	}
	folder := func(name string) bool { // os.path.expanduser(config.get(name) or default): a string when it is set
		_, isString := c[name].(string)
		return isString || pyFalsy(c[name])
	}
	word := func(name, fallback string, allowed ...string) bool {
		w, ok := pluginWord(c[name], fallback)
		return ok && slices.Contains(allowed, w)
	}
	if roots, set := c["roots"]; set && roots != nil {
		list, ok := roots.([]any)
		if !ok {
			return "roots is a list of folders"
		}
		for _, r := range list {
			if s, ok := r.(string); !ok || strings.TrimSpace(s) == "" {
				return "roots is a list of folders"
			}
		}
	}
	if bad := number("timeout_s", "max_output_bytes", "max_read_bytes", "approval_timeout_s"); bad != "" {
		return bad
	}
	if v := c["desk_stream_allow_sites"]; !pyFalsy(v) {
		list, ok := v.([]any)
		if !ok || len(list) > 50 {
			return "desk_stream_allow_sites is a list of up to 50 URLs"
		}
		for _, u := range list {
			if s, ok := u.(string); !ok || s == "" {
				return "desk_stream_allow_sites is a list of up to 50 URLs"
			}
		}
	}
	if v := c["desk_stream_detectors"]; v != nil {
		known := []string{"password_field", "secret_file", "env_print", "manual", "site"}
		list, ok := v.([]any)
		for _, d := range list {
			if s, isString := d.(string); !isString || !slices.Contains(known, s) {
				ok = false
			}
		}
		if !ok {
			return "desk_stream_detectors is a list of " + strings.Join(known, ", ")
		}
	}
	if bad := number("max_desks", "desk_idle_s", "person_quiet_ms", "person_wait_s"); bad != "" {
		return bad
	}
	copilot, isBool := c["copilot"].(bool)
	if c["copilot"] != nil && !isBool {
		return "copilot is true or false"
	}
	if bad := number("desk_profile_max_mb"); bad != "" {
		return bad
	}
	for _, n := range []string{"desk_dir", "browser_profile"} {
		if !folder(n) {
			return n + " is a folder"
		}
	}
	shell, set := c["browser_headless_shell"]
	if !set {
		shell = "auto"
	} else if shell == false {
		shell = "off"
	}
	if s, ok := shell.(string); !ok || strings.TrimSpace(s) == "" || s != "auto" && s != "off" && !strings.HasPrefix(s, "/") {
		return "browser_headless_shell is auto, off or an absolute path"
	}
	if bad := number("browser_idle_s"); bad != "" {
		return bad
	}
	if !word("browser_egress", "public", "public", "open") {
		return "browser_egress is public or open"
	}
	if !word("desk_isolation", "none", "none", "sandbox") {
		return "desk_isolation is none or sandbox"
	}
	if iso, _ := pluginWord(c["desk_isolation"], "none"); iso == "sandbox" {
		if level != "observe" && level != "trusted" {
			return "a desk host for other people runs at level trusted (or observe): nobody is at the machine to approve"
		}
		if copilot {
			return "copilot needs a person at the machine to accept each step: a desk host for other people has none"
		}
	}
	// desk_accessibility: true, false or null (the default, off); never on a desk host for other people.
	a11y, a11yBool := c["desk_accessibility"].(bool)
	if c["desk_accessibility"] != nil && !a11yBool {
		return "desk_accessibility is true or false"
	}
	if iso, _ := pluginWord(c["desk_isolation"], "none"); a11y && iso == "sandbox" {
		return "desk_accessibility is for the owner's desks: a desk lent to other people runs no AT-SPI"
	}
	if bad := number("desk_memory_mb", "desk_cpu_millis", "desk_disk_mb", "desk_pids", "desk_warm"); bad != "" {
		return bad
	}
	if !word("desk_egress", "public", "public", "none") {
		return "desk_egress is public or none"
	}
	if v := c["desk_shared_kinds"]; v != nil {
		list, ok := v.([]any)
		ok = ok && len(list) > 0
		for _, k := range list {
			if s, isString := k.(string); !isString || s != "browser" && s != "desktop" {
				ok = false
			}
		}
		if !ok {
			return "desk_shared_kinds is a list of browser and desktop"
		}
	}
	return number("desk_desktop_memory_mb", "desk_desktop_cpu_millis", "desk_desktop_disk_mb", "desk_desktop_pids")
}

// pyFalsy is Python's "not value" for a value decoded from JSON.
func pyFalsy(v any) bool {
	switch w := v.(type) {
	case nil:
		return true
	case bool:
		return !w
	case float64:
		return w == 0
	case string:
		return w == ""
	case []any:
		return len(w) == 0
	case map[string]any:
		return len(w) == 0
	}
	return false
}

// pluginWord is str(config.get(key) or fallback).strip().lower(): a falsy value (unset, null, "", false, 0, [] or {})
// is the fallback; ok is false for any other value that is not a string, which no allowed word ever equals.
func pluginWord(v any, fallback string) (string, bool) {
	if pyFalsy(v) {
		return fallback, true
	}
	if w, ok := v.(string); ok {
		return strings.ToLower(strings.TrimSpace(w)), true
	}
	return "", false
}

// onPath is shutil.which(name) != None on a PATH of the plugin's own (its env entries replace the Link's PATH): an
// executable file, not a folder, in one of its folders. Windows keeps no execute bits (Go reports none), so there any
// regular file counts.
func onPath(name, path string) bool {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		fi, err := os.Stat(filepath.Join(dir, name))
		if err == nil && fi.Mode().IsRegular() && (runtime.GOOS == "windows" || fi.Mode()&0o111 != 0) {
			return true
		}
	}
	return false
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
	case r.Service && r.Session == "none":
		fmt.Fprintln(w, "  Session:  none reaches the Link: it runs as a system service, without your session's display")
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
