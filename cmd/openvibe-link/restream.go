package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/link"
	"github.com/OpenVibers/OpenVibe.Link/internal/restream"
)

const restreamUsage = `usage:
  openvibe-link restream add <NAME> --platform twitch|kick|youtube|custom --server rtmp(s)://… [--need low|medium|high|ultra]
                  keep a place whose key stays only on this machine; the key is read from stdin, never from the
                  command line (echo "$KEY" | … or paste it when asked)
  openvibe-link restream list [--json]        the places kept here (never their keys)
  openvibe-link restream on|off <NAME>        send to that place, or not
  openvibe-link restream start [--server URL] [--threads N]
                  send your stream from this machine until Ctrl-C to the places you chose "My machine" for on
                  OpenRestream (https://openre.stream); the places kept here are not sent to yet
  openvibe-link restream status [--json]      what "start" is doing now
`

// restreamFile keeps the places whose keys stay only on this machine: <config>/restream-places.json, 0600, like the
// Link's other secrets. OpenVibe is never told its server or key.
const restreamFile = "restream-places.json"

// restreamStatusFile is what `restream start` writes after every report, for `restream status`. It holds no key.
const restreamStatusFile = "restream-status.json"

// restreamAudience is the node-token audience OpenRestream takes from a machine (with openre.output.write).
const restreamAudience = "openvibe.openre"

var restreamName = regexp.MustCompile(`^[\pL\pN][\pL\pN _.-]{0,39}$`)

// restreamPlace is one place kept here. Key is a Secret: it never prints.
type restreamPlace struct {
	Name, Platform, Server, Need string
	Key                          credentials.Secret
	On                           bool
}

type restreamPlaceFile struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Server   string `json:"server"`
	Need     string `json:"need,omitempty"`
	Key      string `json:"key"`
	On       bool   `json:"on"`
}

func loadRestreamPlaces(dir string) ([]restreamPlace, error) {
	path := filepath.Join(dir, restreamFile)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(path); err == nil && runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("%s is readable by others and could not be fixed", path)
		}
	}
	var f struct {
		Places []restreamPlaceFile `json:"places"`
	}
	if json.Unmarshal(b, &f) != nil { // never the decoder's error: it can quote a key
		return nil, fmt.Errorf("%s is not valid JSON", path)
	}
	out := make([]restreamPlace, 0, len(f.Places))
	for _, p := range f.Places {
		out = append(out, restreamPlace{Name: p.Name, Platform: p.Platform, Server: p.Server, Need: p.Need, Key: credentials.NewSecret(p.Key), On: p.On})
	}
	return out, nil
}

func saveRestreamPlaces(dir string, places []restreamPlace) error {
	f := struct {
		Version int                 `json:"version"`
		Places  []restreamPlaceFile `json:"places"`
	}{Version: 1, Places: []restreamPlaceFile{}}
	for _, p := range places {
		f.Places = append(f.Places, restreamPlaceFile{Name: p.Name, Platform: p.Platform, Server: p.Server, Need: p.Need, Key: p.Key.Reveal(), On: p.On})
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".restream-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return errors.New("could not write the places")
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, restreamFile))
}

// changeRestreamPlaces reads the places, changes them and writes them back, one command at a time: two commands at
// once (an add beside an off) never lose each other's change. The lock is a file beside the places, so it holds
// between processes too; one left by a command that died is taken over after a minute.
func changeRestreamPlaces(dir string, change func([]restreamPlace) ([]restreamPlace, error)) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock := filepath.Join(dir, restreamFile+".lock")
	if err := takeRestreamLock(lock, runtime.GOOS, openRestreamLock, 10*time.Second); err != nil {
		return err
	}
	defer os.Remove(lock)
	places, err := loadRestreamPlaces(dir)
	if err != nil {
		return err
	}
	if places, err = change(places); err != nil {
		return err
	}
	return saveRestreamPlaces(dir, places)
}

func openRestreamLock(lock string) (*os.File, error) {
	return os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
}

// restreamLockHeld: the lock is another command's for now. On Windows a lock that command has just removed stays
// "delete pending" while anything still has it open (the Stat of a command waiting beside it, a virus scanner), and
// creating it again is then refused as access denied, not as existing: that is a lock being let go, not a folder this
// user may not write.
func restreamLockHeld(goos string, err error) bool {
	return errors.Is(err, os.ErrExist) || goos == "windows" && errors.Is(err, os.ErrPermission)
}

// takeRestreamLock waits up to wait for the lock. One left by a command that died is taken over after a minute. A
// refusal that lasts the whole wait is returned as it is, so a folder that truly cannot be written says so.
func takeRestreamLock(lock, goos string, open func(string) (*os.File, error), wait time.Duration) error {
	for end := time.Now().Add(wait); ; {
		f, err := open(lock)
		if err == nil {
			f.Close()
			return nil
		}
		if !restreamLockHeld(goos, err) {
			return err
		}
		if st, serr := os.Stat(lock); serr == nil && time.Since(st.ModTime()) > time.Minute {
			_ = os.Remove(lock)
			continue
		}
		if time.Now().After(end) {
			if errors.Is(err, os.ErrExist) {
				return errors.New("another restream command is changing the places here; try again")
			}
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func cmdRestream(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("restream", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, restreamUsage) }
	home := fs.String("home", "", "config and state directory")
	fs.String("log-level", "info", "log level")
	platform := fs.String("platform", "custom", "twitch, kick, youtube or custom (add)")
	server := fs.String("server", "", "the place's rtmp(s):// address (add); OpenVibe's restream server (start)")
	need := fs.String("need", "", "low, medium, high or ultra: one more encode, shared by every place with it (add)")
	threads := fs.Int("threads", 2, "the processor threads each extra encode may use, when there is no GPU (start)")
	asJSON := fs.Bool("json", false, "print JSON (list, status)")
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return 2
		}
		if args = fs.Args(); len(args) == 0 {
			break
		}
		pos, args = append(pos, args[0]), args[1:]
	}
	paths := config.DefaultPaths(*home)
	if len(pos) == 0 {
		fs.Usage()
		return 2
	}
	var err error
	switch {
	case pos[0] == "add" && len(pos) == 2:
		err = restreamAdd(paths, pos[1], *platform, *server, *need, stdin, stdout, stderr)
	case pos[0] == "list" && len(pos) == 1:
		err = restreamList(paths, *asJSON, stdout)
	case (pos[0] == "on" || pos[0] == "off") && len(pos) == 2:
		err = restreamSwitch(paths, pos[1], pos[0] == "on", stdout)
	case pos[0] == "start" && len(pos) == 1:
		if *server == "" {
			*server = "https://openre.stream"
		}
		err = restreamStart(paths, *server, *threads, stdout, stderr)
	case pos[0] == "status" && len(pos) == 1:
		err = restreamStatus(paths, *asJSON, stdout)
	default:
		fs.Usage()
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func restreamAdd(paths config.Paths, name, platform, server, need string, stdin io.Reader, stdout, stderr io.Writer) error {
	if !restreamName.MatchString(name) {
		return errors.New("a name is 1 to 40 letters, digits, spaces, dots, dashes or underscores")
	}
	if !slices.Contains([]string{"twitch", "kick", "youtube", "custom"}, platform) {
		return errors.New("--platform is twitch, kick, youtube or custom")
	}
	if u, err := url.Parse(server); err != nil || (u.Scheme != "rtmp" && u.Scheme != "rtmps") || u.Hostname() == "" || u.User != nil {
		return errors.New("--server is the place's rtmp:// or rtmps:// address, without the key")
	}
	if need != "" && !slices.Contains(restream.Needs, need) {
		return errors.New("--need is low, medium, high or ultra (leave it out to send the picture as it is)")
	}
	if f, ok := stdin.(*os.File); ok {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			fmt.Fprintf(stderr, "Paste the stream key for %s, then press Enter: ", name)
		}
	}
	line, err := bufio.NewReaderSize(io.LimitReader(stdin, 4096), 4096).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return errors.New("could not read the key from stdin")
	}
	key := strings.TrimSpace(line)
	if key == "" || strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return errors.New("no key on stdin (one line, no spaces)")
	}
	word := "Added"
	if err := changeRestreamPlaces(paths.ConfigDir, func(places []restreamPlace) ([]restreamPlace, error) {
		places = slices.DeleteFunc(places, func(p restreamPlace) bool {
			if p.Name == name {
				word = "Replaced"
			}
			return p.Name == name
		})
		return append(places, restreamPlace{Name: name, Platform: platform, Server: server, Need: need, Key: credentials.NewSecret(key), On: true}), nil
	}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s %s. Its key is kept only on this machine (%s); OpenVibe is told its name and platform.\n",
		word, name, filepath.Join(paths.ConfigDir, restreamFile))
	return nil
}

func restreamList(paths config.Paths, asJSON bool, stdout io.Writer) error {
	places, err := loadRestreamPlaces(paths.ConfigDir)
	if err != nil {
		return err
	}
	if asJSON {
		out := []map[string]any{}
		for _, p := range places {
			out = append(out, map[string]any{"name": p.Name, "platform": p.Platform, "server": p.Server, "need": p.Need, "on": p.On, "key": "kept here"})
		}
		return json.NewEncoder(stdout).Encode(out)
	}
	if len(places) == 0 {
		fmt.Fprintln(stdout, "No places kept on this machine. Add one with: openvibe-link restream add <NAME> --server rtmps://… (the key on stdin)")
		return nil
	}
	for _, p := range places {
		state, need := "off", p.Need
		if p.On {
			state = "on"
		}
		if need == "" {
			need = "as it is"
		}
		fmt.Fprintf(stdout, "%-20s %-3s  %-8s %-9s %s  key kept only here\n", p.Name, state, p.Platform, need, p.Server)
	}
	return nil
}

func restreamSwitch(paths config.Paths, name string, on bool, stdout io.Writer) error {
	if err := changeRestreamPlaces(paths.ConfigDir, func(places []restreamPlace) ([]restreamPlace, error) {
		i := slices.IndexFunc(places, func(p restreamPlace) bool { return p.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("no place called %q here (openvibe-link restream list)", name)
		}
		places[i].On = on
		return places, nil
	}); err != nil {
		return err
	}
	word := "off: it stops within a few seconds if it is sending"
	if on {
		word = "on: it is sent to while `restream start` runs"
	}
	fmt.Fprintf(stdout, "%s is %s.\n", name, word)
	return nil
}

// ffmpegHint is the one command that installs ffmpeg here.
func ffmpegHint() string {
	switch runtime.GOOS {
	case "darwin":
		return "brew install ffmpeg"
	case "windows":
		return "winget install Gyan.FFmpeg"
	}
	for _, c := range [][2]string{{"apt-get", "sudo apt-get install ffmpeg"}, {"dnf", "sudo dnf install ffmpeg"},
		{"pacman", "sudo pacman -S ffmpeg"}, {"apk", "sudo apk add ffmpeg"}, {"zypper", "sudo zypper install ffmpeg"}} {
		if _, err := exec.LookPath(c[0]); err == nil {
			return c[1]
		}
	}
	return "your system's package manager"
}

// restreamStartLock is held by the one `restream start` of this machine for as long as it runs.
const restreamStartLock = "restream-start.lock"

// errRestreamRunning: OpenRestream takes one sign-in for each Link. A second start beside the first would end the first's
// run, and the first would sign in again and end the second's, over and over: every output restarted at each
// heartbeat, and two streams to a place for a moment each time.
var errRestreamRunning = errors.New("restream start is already running on this machine (openvibe-link restream status)")

// lockRestreamStart keeps one `restream start` at a time on this machine. The system lets go of the lock when the
// process ends, however it ends, so none is ever left behind.
func lockRestreamStart(stateDir string) (func(), error) {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(stateDir, restreamStartLock), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if !lockFile(f) {
		f.Close()
		return nil, errRestreamRunning
	}
	return func() { f.Close() }, nil
}

func restreamStart(paths config.Paths, server string, threads int, stdout, stderr io.Writer) error {
	unlock, err := lockRestreamStart(paths.StateDir)
	if err != nil {
		return err
	}
	defer unlock()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		return fmt.Errorf("ffmpeg is not installed; install it with: %s", ffmpegHint())
	}
	creds, err := credentials.Load(paths.CredentialFile(), nil)
	if err != nil || !creds.NetworkPaired() {
		return errors.New("this machine is not added to OpenVibe yet: add it on openvibe.bot/machines first")
	}
	cfg, err := config.Load(paths.ConfigFile())
	if err != nil {
		return err
	}
	if threads < 1 || threads > 64 {
		return errors.New("--threads is 1 to 64")
	}
	encoder := deskEncoder(cfg)
	ts := link.NewTokenSourceFor(creds, nil, "openvibe-link/"+version, restreamAudience)
	name, _ := os.Hostname()
	if err := paths.Ensure(); err != nil {
		return err
	}
	set := restream.LoadSettings(paths.StateDir)
	report := restreamReporter(paths.StateDir, server, set, stdout)
	defer os.Remove(filepath.Join(paths.StateDir, restreamStatusFile))
	defer restream.ClearSnapshot(paths.StateDir)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(stdout, "Sending from this machine for %s, until Ctrl-C. Encoder: %s. See `openvibe-link restream status`.\n", server,
		map[bool]string{true: "the GPU (VA-API)", false: fmt.Sprintf("libx264 on at most %d threads per encode", threads)}[encoder == "vaapi"])
	return restream.RunOwn(ctx, restream.OwnOptions{Base: server, Name: name, Version: version,
		Token: func(ctx context.Context) (string, error) {
			tok, err := ts.Token(ctx)
			return tok.Reveal(), err
		},
		Sender: restream.Options{FFmpeg: ff, Encoder: encoder, Threads: threads,
			AllowPrivateNow: func() bool { return restream.LoadSettings(paths.StateDir).AllowPrivate }},
		Lends: func() []restream.Lend { // made only in Link's panel here; a file that cannot be read lends nothing
			lends, err := restream.LoadLends(paths.ConfigDir)
			if err != nil {
				fmt.Fprintln(stderr, "restream:", err)
			}
			return lends
		},
		Status: report})
}

// restreamReporter says what this machine's own settings mean before anything is sent, and gives the report that
// runs after every heartbeat: `restream status`'s file and the panel's snapshot (the outputs held now, no key).
func restreamReporter(stateDir, server string, set restream.Settings, stdout io.Writer) func([]restream.OutputState, *restream.Sender) {
	if set.AllowPrivate {
		fmt.Fprintln(stdout, "Places inside your network are allowed (Link's panel on this machine).")
	}
	if u := set.Upload; u != nil {
		n := restream.Fits(u.Kbps, restream.DefaultQualityKbps)
		fmt.Fprintf(stdout, "Your upload test said %s: about %d %s at %s.\n", restream.Rate(u.Kbps), n,
			map[bool]string{true: "place", false: "places"}[n == 1], restream.Rate(restream.DefaultQualityKbps))
	} else {
		fmt.Fprintln(stdout, "No upload test yet: run one in Link's panel to know how many places this machine carries.")
	}
	status := filepath.Join(stateDir, restreamStatusFile)
	var meter restream.Meter
	warned := 0
	return func(outs []restream.OutputState, s *restream.Sender) {
		slices.SortFunc(outs, func(a, b restream.OutputState) int { return strings.Compare(a.Name+a.OutputID, b.Name+b.OutputID) })
		b, _ := json.Marshal(map[string]any{"updated_at": time.Now().UTC(), "server": server, "outputs": outs})
		if os.WriteFile(status+".tmp", append(b, '\n'), 0o600) == nil {
			_ = os.Rename(status+".tmp", status)
		}
		snap := s.Snapshot(restream.SourceOpenVibe, restream.KeysSealed, &meter, time.Now())
		on := 0
		snap.Places = []restream.State{}
		for _, o := range outs {
			snap.Places = append(snap.Places, restream.State{Place: o.Name, State: o.State, Attempts: o.Attempts, LastError: o.LastError, Waits: o.Waits, Kbps: o.Kbps})
			if o.State != "failed" && o.State != "refused" && o.State != "stopped" {
				on++
			}
		}
		_ = restream.WriteSnapshot(stateDir, snap)
		// The warning comes when OpenRestream hands over more places than the upload carries, once for each count.
		if u := set.Upload; u != nil && on != warned {
			if w := restream.Warning(on, *u, restream.DefaultQualityKbps); w != "" {
				fmt.Fprintln(stdout, w)
			}
			warned = on
		}
	}
}

func restreamStatus(paths config.Paths, asJSON bool, stdout io.Writer) error {
	var st struct {
		UpdatedAt time.Time              `json:"updated_at"`
		Server    string                 `json:"server"`
		Outputs   []restream.OutputState `json:"outputs"`
	}
	b, err := os.ReadFile(filepath.Join(paths.StateDir, restreamStatusFile))
	running := err == nil && json.Unmarshal(b, &st) == nil && time.Since(st.UpdatedAt) < time.Minute
	if asJSON {
		if !running {
			st.Outputs = nil
		}
		return json.NewEncoder(stdout).Encode(map[string]any{"running": running, "server": st.Server, "outputs": st.Outputs})
	}
	if !running {
		fmt.Fprintln(stdout, "Restream is not running on this machine. Start it with: openvibe-link restream start")
		return nil
	}
	fmt.Fprintf(stdout, "Sending for %s (updated %s ago).\n", st.Server, time.Since(st.UpdatedAt).Round(time.Second))
	if len(st.Outputs) == 0 {
		fmt.Fprintln(stdout, "No places to send to right now: choose \"My machine\" for them in OpenVibe's Restream tab.")
	}
	for _, o := range st.Outputs {
		line := fmt.Sprintf("%-20s %-9s", o.Name, o.State)
		if o.For != "" {
			line += " for " + o.For
		}
		if o.Kbps > 0 {
			line += fmt.Sprintf(" %.0f kbit/s", o.Kbps)
		}
		if o.Attempts > 0 {
			line += fmt.Sprintf(" attempt %d", o.Attempts)
		}
		if o.LastError != "" {
			line += ": " + o.LastError
		}
		if o.State == "waiting" && o.Waits != "" {
			line += ": " + o.Waits
		}
		fmt.Fprintln(stdout, line)
	}
	return nil
}
