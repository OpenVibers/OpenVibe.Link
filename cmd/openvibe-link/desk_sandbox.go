package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	linkegress "github.com/OpenVibers/OpenVibe.Link/internal/egress"
	"github.com/OpenVibers/OpenVibe.Link/internal/worker"
)

// listFlag gathers a repeatable flag.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

const deskSandboxUsage = `usage: openvibe-link desk-sandbox [--home DIR] [--memory-mb N] [--cpu-millis N] [--disk-mb N] [--pids N]
         [--bind PATH]... [--setenv NAME=VALUE]... [--egress public] [--ptys]
         [--link-egress-desk DESK [--link-egress-app NAME] | --link-egress-late] -- PROGRAM [ARG]...

Runs one desk's program (its browser) confined, for a desk host that serves people other than its owner: in the
jobs' sandbox (worker.run_as, its own namespaces and cgroup, only the system paths, its /tmp and the read-only binds
under /opt, /usr/local or /etc/fonts), with fds 3 and 4 passed through as its --remote-debugging-pipe. Needs what
jobs need (root with worker.run_as, cgroup v2 delegated); --egress public needs worker.egress public. Exits with the
program's code; 125 when the sandbox could not be set up. --ptys gives it pseudo-terminals of its own (a new devpts
instance: a lent desktop's terminal needs them). --link-egress-late starts a warm browser for a cloud desk not yet
known: its bridge reaches nothing until one cloud desk's name arrives as one line on stdin; it answers "bound" on
stdout once that desk's plan is in place, or "refused" and ends the desk. A cloud desk reaches its plan's bridge and
nothing else, without --egress public. --link-egress-app NAME is a lent desktop's: the bridge's browser flags go to
its app NAME (in desk-display's apps, the last argument), not to the program.
`

// deskPipe answers the desk's two pipe ends (its fds 3 and 4); tests replace it.
var deskPipe = inheritedDeskPipe

// cmdDeskSandbox is `openvibe-link desk-sandbox`; it parses its own flags, up to "--", so the program's flags (a
// browser's) are never read as the Link's.
func cmdDeskSandbox(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("desk-sandbox", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, deskSandboxUsage) }
	home := fs.String("home", "", "config and state directory")
	memMB := fs.Int64("memory-mb", 1024, "memory.max of the desk, in MiB (swap off)")
	cpu := fs.Int64("cpu-millis", 1000, "CPU of the desk, in thousandths of a core (1000 = one core)")
	diskMB := fs.Int64("disk-mb", 512, "the size of the desk's /tmp, where its profile lives, in MiB")
	pids := fs.Int64("pids", 256, "the most processes and threads of the desk")
	egress := fs.String("egress", "", `"public" to reach the public internet (never the host's networks); none by default`)
	linkDesk := fs.String("link-egress-desk", "", "the cloud desk assigned by Run")
	late := fs.Bool("link-egress-late", false, "a warm browser: the cloud desk's name comes on stdin, its plan is bound then")
	proxyApp := fs.String("link-egress-app", "", "a lent desktop: the app that gets the bridge's browser flags (browser)")
	ptys := fs.Bool("ptys", false, "pseudo-terminals of its own (a new devpts instance), for a lent desktop's terminal")
	var binds, env listFlag
	fs.Var(&binds, "bind", "a read-only path the program needs (repeatable): its install directory, /etc/fonts")
	fs.Var(&env, "setenv", "NAME=VALUE in the program's environment (repeatable); it gets nothing else")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	argv := fs.Args()
	if len(argv) == 0 || (*late && *linkDesk != "") || (*proxyApp != "" && *linkDesk == "") {
		fs.Usage()
		return 2
	}
	// Started by a plugin, it reads the config of the Link that started it (which names the plugin's environment).
	paths := config.DefaultPaths(*home)
	if c, st := os.Getenv(config.EnvConfigDir), os.Getenv(config.EnvStateDir); *home == "" && c != "" && st != "" {
		paths = config.Paths{ConfigDir: c, StateDir: st}
	}
	cfg, err := config.Load(paths.ConfigFile())
	if err != nil {
		fmt.Fprintln(stderr, "desk-sandbox:", err)
		return 125
	}
	wcfg := cfg.Worker
	wcfg.LinkDirs = []string{paths.ConfigDir, paths.StateDir} // as the Link's own jobs: no desk sees them
	in, out, err := deskPipe()
	if err != nil {
		fmt.Fprintln(stderr, "desk-sandbox:", err)
		return 125
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	ctx, end := context.WithCancel(ctx) // a warm browser whose plan cannot be bound ends here
	defer end()
	var proxy func(string) (string, func(), error)
	if *linkDesk != "" || *late {
		if !*late && !linkegress.IsCloudDesk(*linkDesk) {
			fmt.Fprintln(stderr, "invalid cloud desk")
			return 125
		}
		creds, e := credentials.Load(paths.CredentialFile(), nil)
		if e != nil || !creds.NetworkPaired() {
			fmt.Fprintln(stderr, "computer sign-in unavailable")
			return 125
		}
		client := linkegress.NewClient(creds)
		var plan linkegress.Plan
		if !*late {
			if plan, e = client.Desk(ctx, *linkDesk); e != nil {
				fmt.Fprintln(stderr, "browsing connection unavailable")
				return 125
			}
		}
		proxy = func(gateway string) (string, func(), error) {
			listener, e := net.Listen("tcp", net.JoinHostPort(gateway, "0"))
			if e != nil {
				return "", nil, e
			}
			proxyCtx, cancelProxy := context.WithCancel(ctx)
			// Refresh the plan while the desk runs: a removed or reassigned route must stop
			// applying here, not only at the next desk launch. A warm browser's desk is refreshed
			// once a lease bound it. A plan holding a link credential is re-read only when Network
			// keeps credentials stable: Network main replaces them on every read.
			var server *http.Server
			if *late {
				var bind func(string, linkegress.Plan) error
				server, bind = linkegress.LateBridgeWithRefresh(proxyCtx, listener, func(desk string) (linkegress.Plan, error) {
					return client.Desk(proxyCtx, desk)
				})
				go bindLateDesk(ctx, os.Stdin, os.Stdout, client.Desk, bind, end)
			} else {
				server = linkegress.BridgeWithRefresh(proxyCtx, listener, plan, func() (linkegress.Plan, error) {
					return client.Desk(proxyCtx, *linkDesk)
				})
			}
			return listener.Addr().String(), func() { cancelProxy(); _ = server.Close() }, nil
		}
	}
	code, err := worker.RunDesk(ctx, wcfg, worker.DeskSpec{Argv: argv, Env: env, Binds: binds, Proxy: proxy, ProxyApp: *proxyApp,
		MemBytes: *memMB << 20, CPUMillis: *cpu, DiskBytes: *diskMB << 20, Pids: *pids, Egress: *egress, Ptys: *ptys,
		In: in, Out: out, Stderr: os.Stderr})
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(stderr, "desk-sandbox:", err)
		return 125
	}
	return code
}

// bindLateDesk binds a warm browser's bridge to the one cloud desk that took it: it reads that desk's name, one line on
// in (from the plugin; the browser in the sandbox has no way to it), reads the desk's plan from the Network as a cold
// start does, and answers "bound" on out once the bridge carries that plan (it follows that desk's plan from then on).
// A name that is not a cloud desk, no name, a plan that cannot be had or bound: "refused", and end() ends the desk
// with its browser, which never reached anything.
func bindLateDesk(ctx context.Context, in io.Reader, out io.Writer, plan func(context.Context, string) (linkegress.Plan, error),
	bind func(string, linkegress.Plan) error, end func()) {
	line, err := bufio.NewReader(io.LimitReader(in, 64)).ReadString('\n')
	desk := strings.TrimSpace(line)
	if err == nil && linkegress.IsCloudDesk(desk) {
		if p, e := plan(ctx, desk); e == nil && bind(desk, p) == nil {
			_, _ = io.WriteString(out, "bound\n")
			return
		}
	}
	_, _ = io.WriteString(out, "refused\n")
	end()
}
