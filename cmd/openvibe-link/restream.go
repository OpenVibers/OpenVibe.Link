package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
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
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
	"github.com/OpenVibers/OpenVibe.Link/internal/service"
)

const restreamUsage = `usage:
  openvibe-link restream add <NAME> --platform twitch|kick|youtube|custom --server rtmp(s)://… [--need low|medium|high|ultra]
                  keep a place whose key stays only on this machine; the key is read from stdin, never from the
                  command line (echo "$KEY" | … or paste it when asked)
  openvibe-link restream list [--json]        the places kept here (never their keys)
  openvibe-link restream on|off <NAME>        send to that place, or not
  openvibe-link restream on|off               "Send my streams from this machine": Link's service sends to the
                  places you chose "My machine" for on OpenRestream (https://openre.stream), and starts again by
                  itself after a crash or a restart; off hands every place back first
  openvibe-link restream start [--server URL] [--threads N]
                  the same by hand, until Ctrl-C, for a try (not while the service sends); the places kept here
                  are not sent to yet
  openvibe-link restream status [--json]      on or off, what it waits for, or what it sends now
  openvibe-link restream test                 the upload test: about how many places this machine carries (runs
                  only when you type it; OpenRestream is told with the next heartbeat)
  openvibe-link restream recipe list|show <name>|check <file.json> [--places …] [--json]
                  what this machine would do with your stream: the blocks of a recipe and what each costs here;
                  it changes nothing
`

// restreamFile keeps the places whose keys stay only on this machine: <config>/restream-places.json, 0600, like the
// Link's other secrets. OpenVibe is never told its server or key.
const restreamFile = "restream-places.json"

// restreamStatusFile is what `restream start` writes after every report, for `restream status`. It holds no key.
const restreamStatusFile = "restream-status.json"

// restreamServer is OpenRestream, the coordinator of way A.
const restreamServer = "https://openre.stream"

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
	for end := time.Now().Add(10 * time.Second); ; {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		if st, err := os.Stat(lock); err == nil && time.Since(st.ModTime()) > time.Minute {
			_ = os.Remove(lock)
			continue
		}
		if time.Now().After(end) {
			return errors.New("another restream command is changing the places here; try again")
		}
		time.Sleep(20 * time.Millisecond)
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
	case (pos[0] == "on" || pos[0] == "off") && len(pos) == 1:
		err = restreamSendHere(paths, pos[0] == "on", *home == "" && os.Getenv(config.EnvHome) == "", stdout)
	case (pos[0] == "on" || pos[0] == "off") && len(pos) == 2:
		err = restreamSwitch(paths, pos[1], pos[0] == "on", stdout)
	case pos[0] == "start" && len(pos) == 1:
		if *server == "" {
			*server = restreamServer
		}
		err = restreamStart(paths, *server, *threads, stdout, stderr)
	case pos[0] == "test" && len(pos) == 1:
		err = restreamTest(paths, stdout)
	case pos[0] == "status" && len(pos) == 1:
		err = restreamStatus(paths, *asJSON, *home == "" && os.Getenv(config.EnvHome) == "", stdout)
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

// restreamStartLock is held by the one sender of this machine for as long as it runs: `restream start`, or Link's
// service while "Send my streams from this machine" is on. Who holds it is written after the first byte (the one
// Windows locks), so the other can say who sends. restreamWhoLock is held, for a moment only, around taking it and
// writing who, and around finding it taken and reading who: the other never reads who before it is written.
const (
	restreamStartLock = "restream-start.lock"
	restreamWhoLock   = "restream-start-who.lock"
)

// restreamLockTaken, when set (a test only), is called once the sender's lock is taken, before who is written.
var restreamLockTaken func()

// Who holds the lock.
const (
	restreamByHand    = "start"
	restreamByService = "service"
)

// errRestreamRunning: OpenRestream takes one sign-in for each Link. A second start beside the first would end the first's
// run, and the first would sign in again and end the second's, over and over: every output restarted at each
// heartbeat, and two streams to a place for a moment each time.
var (
	errRestreamRunning = errors.New("restream start is already running on this machine (openvibe-link restream status)")
	errRestreamService = errors.New("Link's service already sends your streams from this machine (openvibe-link restream status); " +
		"to try by hand, turn it off first: openvibe-link restream off")
)

// lockRestreamStart keeps one sender at a time on this machine. The system lets go of the lock when the process
// ends, however it ends, so none is ever left behind.
func lockRestreamStart(stateDir, who string) (func(), error) {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}
	whoLock := filepath.Join(stateDir, restreamWhoLock)
	endWho, err := restream.Lock(whoLock)
	if err != nil {
		return nil, err
	}
	defer endWho()
	chownLikeDir(whoLock, stateDir) // a start by hand with sudo leaves it to the service's account
	f, err := os.OpenFile(filepath.Join(stateDir, restreamStartLock), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if !lockFile(f) {
		b := make([]byte, 8)
		n, _ := f.ReadAt(b, 1)
		f.Close()
		if strings.TrimSpace(string(b[:n])) == restreamByService {
			return nil, errRestreamService
		}
		return nil, errRestreamRunning
	}
	if restreamLockTaken != nil {
		restreamLockTaken()
	}
	_, _ = f.WriteAt([]byte(fmt.Sprintf("%-8s", who)), 1) // a fixed width: nothing of an earlier holder is left
	return func() { f.Close() }, nil
}

var errNotAdded = errors.New("this machine is not added to OpenVibe yet: add it on openvibe.bot/machines first")

// errNoFFmpeg: nothing is sent without it. The service waits for it and says the one command that installs it.
var errNoFFmpeg = errors.New("ffmpeg is not installed")

func ffmpegInstall() string {
	if c := restream.FindFFmpeg().Install; c != "" {
		return "install it with: " + c
	}
	return "get it from https://ffmpeg.org/download.html"
}

func restreamStart(paths config.Paths, server string, threads int, stdout, stderr io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := restreamHere(ctx, paths, restreamByHand, server, threads, stdout)
	if errors.Is(err, errNoFFmpeg) {
		return fmt.Errorf("ffmpeg is not installed; install it with: %s", ffmpegHint())
	}
	return err
}

// restreamHere is the own worker of this machine until ctx ends, for `restream start` and for Link's service.
func restreamHere(ctx context.Context, paths config.Paths, who, server string, threads int, stdout io.Writer) error {
	unlock, err := lockRestreamStart(paths.StateDir, who)
	if err != nil {
		return err
	}
	defer unlock()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		return errNoFFmpeg
	}
	creds, err := credentials.Load(paths.CredentialFile(), nil)
	if err != nil || !creds.NetworkPaired() {
		return errNotAdded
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
	fmt.Fprintf(stdout, "Sending from this machine for %s, until Ctrl-C. Encoder: %s. See `openvibe-link restream status`.\n", server,
		map[bool]string{true: "the GPU (VA-API)", false: fmt.Sprintf("libx264 on at most %d threads per encode", threads)}[encoder == "vaapi"])
	return restream.RunOwn(ctx, restream.OwnOptions{Base: server, Name: name, Version: version,
		Token: func(ctx context.Context) (string, error) {
			tok, err := ts.Token(ctx)
			return tok.Reveal(), err
		},
		Sender: restream.Options{FFmpeg: ff, Encoder: encoder, Threads: threads,
			AllowPrivateNow: func() bool { return restream.LoadSettings(paths.StateDir).AllowPrivate }},
		Status: report, Fits: func() (int, bool) { return restreamFits(paths.StateDir) },
		Shapes: os.Getenv("OPENVIBE_LINK_SHAPES") == "on"}) // upright and square places made here; off by default
}

// How Link's service keeps the switch: it reads it every restreamPoll; a wait (no ffmpeg, not paired, a start by
// hand) is tried again every restreamRetry; after a run that failed the pause grows from restreamFirstPause,
// doubling up to restreamMaxPause, and starts from the first again after a run that held restreamSteady.
var (
	restreamPoll       = 2 * time.Second
	restreamRetry      = time.Minute
	restreamFirstPause = 5 * time.Second
	restreamMaxPause   = 5 * time.Minute
	restreamSteady     = time.Minute
)

// restreamStop is the kill switch as the service's restream obeys it: held says whether a stop is latched now
// (`openvibe-link stop`, Pause everything, the owner's stop from the network, or one left on disk from before a
// restart), and changed has a signal after each change of the latch.
type restreamStop struct {
	held    func() bool
	changed <-chan struct{}
}

// restreamService is "Send my streams from this machine" in Link's service: while the switch is on and no stop is
// latched it runs the own worker (run), starts it again after a crash with a growing pause, and after a restart of
// the service by itself. Off, or a stop, ends run's context: RunOwn hands every output back (its stop call) before
// it returns, and nothing runs again until the switch is on and the stop is released. It returns once ctx ends and
// run has returned. Each reason to wait is logged once, not at every try.
const restreamHolds = "restream holds: everything is stopped on this machine; it sends again after `openvibe-link resume`"

func restreamService(ctx context.Context, stateDir string, log *slog.Logger, stop restreamStop, run func(context.Context) error) {
	pause, said := restreamFirstPause, ""
	say := func(msg string, args ...any) {
		if s := fmt.Sprint(append([]any{msg}, args...)...); s != said {
			said = s
			log.Warn(msg, args...)
		}
	}
	// What it waits for, for `restream status` and the panel: written when it changes, gone while off.
	noted := ""
	note := func(w restream.Wait) {
		if w.For != noted || w.For == restream.WaitRestart {
			w.At = time.Now().UTC()
			if restream.WriteWait(stateDir, w) == nil {
				noted = w.For
			}
		}
	}
	restream.ClearWait(stateDir) // one left by a service that was killed
	defer restream.ClearWait(stateDir)
	for ctx.Err() == nil {
		send := restream.LoadSettings(stateDir).Send
		if held := stop.held(); held || !send {
			switch {
			case send:
				say(restreamHolds)
				note(restream.Wait{For: restream.WaitStop})
			case said != "":
				log.Info("restream: sending from this machine is off")
				said = ""
			}
			if !send && noted != "" {
				restream.ClearWait(stateDir)
				noted = ""
			}
			pause = restreamFirstPause
			restreamWait(ctx, stateDir, restreamPoll, stop, false)
			continue
		}
		rctx, cancel := context.WithCancel(ctx)
		watched := make(chan struct{})
		go func() { defer close(watched); restreamWait(rctx, stateDir, 0, stop, true); cancel() }() // off or a stop ends the run
		began := time.Now()
		if said == "" || said == restreamHolds {
			log.Info("restream: sending from this machine is on")
			said = "on"
		}
		note(restream.Wait{For: restream.WaitStarting})
		err := run(rctx)
		off := rctx.Err() != nil
		cancel()
		<-watched
		wait := restreamRetry
		switch {
		case off || ctx.Err() != nil:
			continue
		case errors.Is(err, errNoFFmpeg):
			say("restream waits for ffmpeg; tried again every minute", "do", ffmpegInstall())
			note(restream.Wait{For: restream.WaitFFmpeg, Do: restream.FindFFmpeg().Install})
		case errors.Is(err, errRestreamRunning):
			say("restream waits: `openvibe-link restream start` runs by hand here; the service sends once it ends")
			note(restream.Wait{For: restream.WaitByHand})
		case errors.Is(err, errNotAdded):
			say("restream waits: this machine is not added to OpenVibe yet (openvibe.bot/machines); tried again every minute")
			note(restream.Wait{For: restream.WaitPairing})
		default:
			if time.Since(began) >= restreamSteady {
				pause = restreamFirstPause
			}
			wait, pause = pause, min(pause*2, restreamMaxPause)
			say("restream ended; it starts again by itself", "err", err, "pause", wait.String())
			why := ""
			if err != nil {
				if r := []rune(err.Error()); len(r) > 200 {
					why = string(r[:200]) + "…"
				} else {
					why = string(r)
				}
			}
			note(restream.Wait{For: restream.WaitRestart, Do: why, Again: time.Now().Add(wait).UTC()})
		}
		restreamWait(ctx, stateDir, wait, stop, true)
	}
}

// restreamWait waits d (without end when d is 0) or until ctx ends. With untilOff it also ends once the switch is
// off or a stop is latched, at once on the latch's signal; without, any change of the latch ends it.
func restreamWait(ctx context.Context, stateDir string, d time.Duration, stop restreamStop, untilOff bool) {
	var end <-chan time.Time
	if d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		end = t.C
	}
	tick := time.NewTicker(restreamPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-end:
			return
		case <-stop.changed:
			if !untilOff || stop.held() {
				return
			}
		case <-tick.C:
			if untilOff && (stop.held() || !restream.LoadSettings(stateDir).Send) {
				return
			}
		}
	}
}

// restreamSendHere is `openvibe-link restream on|off`: the machine's switch, set only on this machine.
func restreamSendHere(paths config.Paths, on, defaultHome bool, stdout io.Writer) error {
	// Under the lock the panel's changes hold too: its upload test or address switch saved at the same moment is kept.
	if err := restream.ChangeSettings(paths.StateDir, func(s *restream.Settings) { s.Send = on }); err != nil {
		return fmt.Errorf("could not keep the switch in %s (run with sudo): %w", paths.StateDir, err)
	}
	for _, f := range []string{"restream.json", restream.SettingsLock} { // the service's account reads and locks them
		chownLikeDir(filepath.Join(paths.StateDir, f), paths.StateDir)
	}
	if !on {
		fmt.Fprintln(stdout, "Sending from this machine is off. Link's service hands every place back to OpenRestream within a few seconds, then stops.")
		return nil
	}
	fmt.Fprintln(stdout, "Sending from this machine is on. Link's service sends your streams to the places you chose \"My machine\" for, "+
		"without a terminal, and starts again by itself after a crash or a restart. Turn it off with: openvibe-link restream off")
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		fmt.Fprintf(stdout, "It waits for ffmpeg: %s. Link tries again every minute.\n", ffmpegInstall())
	}
	fmt.Fprintln(stdout, "How many places this machine carries: run the upload test in Link's panel, or: openvibe-link restream test")
	if defaultHome && serviceStatus(service.Options{Arguments: []string{"run"}}) != "running" {
		fmt.Fprintln(stdout, "Link's service is not running here: start it with `sudo openvibe-link install`.")
	}
	return nil
}

// restreamFits is how many places the person's last upload test carries at the usual quality, for the heartbeat's
// `fits`; false before a test.
func restreamFits(stateDir string) (int, bool) {
	u := restream.LoadSettings(stateDir).Upload
	if u == nil {
		return 0, false
	}
	return restream.Fits(u.Kbps, restream.DefaultQualityKbps), true
}

// restreamUploadTestURL is where `restream test` sends its bytes; a test points it at its own server.
var restreamUploadTestURL = restream.DefaultUploadTest

// restreamTestLatchPoll is how often `restream test` reads the stop latch while it runs: as often as Link's service
// reads it, so Pause everything or `openvibe-link stop` ends the test within it.
var restreamTestLatchPoll = 250 * time.Millisecond

var errRestreamTestPaused = errors.New("Link was paused: the upload test stopped and nothing was kept")

// restreamTest is `openvibe-link restream test`: the panel's upload test from the terminal, run only when typed. The
// result is kept beside the panel's, and OpenRestream is told with the next heartbeat. It holds the machine's
// upload-test lock, so the panel's test and this one never run beside each other; a stop latched while it runs ends
// it, and one latched before its result is written (read again under restream.json's lock) keeps nothing.
func restreamTest(paths config.Paths, stdout io.Writer) error {
	latch, _ := safety.OpenLatch(paths.LatchFile()) // never nil: a file it cannot read holds the stop
	paused := func() bool {
		_, _ = latch.Reload()
		return latch.State().Stopped()
	}
	if paused() {
		return errors.New("Link is paused: resume it first (openvibe-link resume)")
	}
	lock := filepath.Join(paths.StateDir, restream.UploadTestLock)
	unlock, ok, err := restream.TryLock(lock)
	if err != nil {
		return fmt.Errorf("could not take the upload test's lock in %s (run with sudo): %w", paths.StateDir, err)
	}
	if !ok {
		return errors.New("an upload test is already running (Link's panel or another terminal)")
	}
	defer unlock()
	chownLikeDir(lock, paths.StateDir) // the service's account takes it for the panel's test
	if restream.Busy(paths.StateDir, time.Now()) {
		return errors.New("stop sending first: the test would take the upload your places use (openvibe-link restream off)")
	}
	fmt.Fprintf(stdout, "Testing your upload for %s…\n", restream.UploadTestFor)
	sctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancelCause(sctx)
	defer cancel(nil)
	go func() {
		t := time.NewTicker(restreamTestLatchPoll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if paused() {
					cancel(errRestreamTestPaused)
					return
				}
			}
		}
	}()
	u, err := restream.MeasureUpload(ctx, nil, restreamUploadTestURL, restream.UploadTestFor)
	if err != nil {
		if errors.Is(context.Cause(ctx), errRestreamTestPaused) {
			return errRestreamTestPaused
		}
		return err
	}
	if err := restream.ChangeSettingsIf(paths.StateDir, func(s *restream.Settings) error {
		if errors.Is(context.Cause(ctx), errRestreamTestPaused) || paused() {
			return errRestreamTestPaused
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		s.Upload = &u
		return nil
	}); err != nil {
		if errors.Is(err, errRestreamTestPaused) || errors.Is(err, context.Canceled) {
			return err
		}
		return fmt.Errorf("could not keep the result in %s (run with sudo): %w", paths.StateDir, err)
	}
	for _, f := range []string{"restream.json", restream.SettingsLock} {
		chownLikeDir(filepath.Join(paths.StateDir, f), paths.StateDir)
	}
	n := restream.Fits(u.Kbps, restream.DefaultQualityKbps)
	fmt.Fprintf(stdout, "Your upload: %s. It carries about %d %s at %s. OpenRestream is told with the next heartbeat.\n",
		restream.Rate(u.Kbps), n, map[bool]string{true: "place", false: "places"}[n == 1], restream.Rate(restream.DefaultQualityKbps))
	return nil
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
		fmt.Fprintln(stdout, "No upload test yet: run one in Link's panel, or `openvibe-link restream test`, to know how many places this machine carries.")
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

// restreamNow is, while nothing sends, what Link's service waits for: in one or two sentences, and as status --json's
// waits and do (empty while off). A service that is not running says nothing any more, whatever file it left behind
// (killed, or stopped while systemd waited to start it again): its last wait is not what happens now.
func restreamNow(paths config.Paths, defaultHome bool) (say, waits, do string) {
	if !restream.LoadSettings(paths.StateDir).Send {
		return "Off. Turn it on with: openvibe-link restream on", "", ""
	}
	if defaultHome && serviceStatus(service.Options{Arguments: []string{"run"}}) != "running" {
		return "On. It waits for Link's service, which is not running here: sudo openvibe-link install", restreamWaitService, "sudo openvibe-link install"
	}
	if w, ok := restream.ReadWait(paths.StateDir); ok {
		return w.Say(time.Now()), w.For, w.Do
	}
	return "On. It is starting.", "", ""
}

// restreamWaitService is status --json's waits while the switch is on and Link's service is not running.
const restreamWaitService = "service"

func restreamStatus(paths config.Paths, asJSON, defaultHome bool, stdout io.Writer) error {
	var st struct {
		UpdatedAt time.Time              `json:"updated_at"`
		Server    string                 `json:"server"`
		Outputs   []restream.OutputState `json:"outputs"`
	}
	// The switch read as off when it could not be read (the service's state folder is 0700 for its account) would
	// tell a person whose restream is on to turn it on.
	if f, err := os.Open(filepath.Join(paths.StateDir, "restream.json")); err == nil {
		f.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("could not read the switch in %s (run with sudo): %w", paths.StateDir, err)
	}
	b, err := os.ReadFile(filepath.Join(paths.StateDir, restreamStatusFile))
	running := err == nil && json.Unmarshal(b, &st) == nil && time.Since(st.UpdatedAt) < time.Minute
	if asJSON {
		if !running {
			st.Outputs = nil
		}
		out := map[string]any{"running": running, "server": st.Server, "outputs": st.Outputs, "on": restream.LoadSettings(paths.StateDir).Send}
		if _, waits, do := restreamNow(paths, defaultHome); waits != "" && !running {
			out["waits"], out["do"] = waits, do
		}
		return json.NewEncoder(stdout).Encode(out)
	}
	if !running {
		say, _, _ := restreamNow(paths, defaultHome)
		fmt.Fprintln(stdout, say)
		return nil
	}
	fmt.Fprintf(stdout, "Sending for %s (updated %s ago).\n", st.Server, time.Since(st.UpdatedAt).Round(time.Second))
	if len(st.Outputs) == 0 {
		fmt.Fprintln(stdout, "No places to send to right now: choose \"My machine\" for them in OpenVibe's Restream tab.")
	}
	for _, o := range st.Outputs {
		line := fmt.Sprintf("%-20s %-9s", o.Name, o.State)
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
