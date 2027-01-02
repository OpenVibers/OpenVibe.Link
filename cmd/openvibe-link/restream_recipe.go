package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/restream"
	"github.com/OpenVibers/OpenVibe.Link/internal/specs"
)

const recipeUsage = `usage:
  openvibe-link restream recipe list                the ready recipes
  openvibe-link restream recipe show <name>         a ready recipe's blocks, and what each costs on this machine
  openvibe-link restream recipe check <file.json>   check a recipe of your own, and what each block costs here
    [--places twitch,kick,…] [--json]               the places to count costs for (default: one of each big platform)
`

// cmdRestreamRecipe is `openvibe-link restream recipe`: it reads, checks and prices recipes, and changes nothing.
// A file given to check comes from this machine, so an own command is allowed in it unless this machine is lent.
func cmdRestreamRecipe(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "list" && args[0] != "show" && args[0] != "check") {
		fmt.Fprint(stderr, recipeUsage)
		return 2
	}
	verb := args[0]
	fs := flag.NewFlagSet("restream recipe "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	home := fs.String("home", "", "config and state directory")
	placesArg := fs.String("places", "twitch,kick,youtube,tiktok", "the places to count costs for")
	asJSON := fs.Bool("json", false, "print JSON")
	var names []string // the name may come before or after the flags
	for rest := args[1:]; ; rest = fs.Args()[1:] {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		names = append(names, fs.Arg(0))
	}
	if verb == "list" {
		for _, r := range restream.Ready() {
			fmt.Fprintf(stdout, "%s (%d %s)\n", r.Name, len(r.Branches), map[bool]string{true: "branch", false: "branches"}[len(r.Branches) == 1])
		}
		return 0
	}
	if len(names) != 1 {
		fmt.Fprint(stderr, recipeUsage)
		return 2
	}
	paths := config.DefaultPaths(*home)
	var r restream.Recipe
	if verb == "show" {
		for _, ready := range restream.Ready() {
			if strings.EqualFold(ready.Name, names[0]) || strings.EqualFold(strings.ReplaceAll(ready.Name, " ", "-"), names[0]) {
				r = ready
			}
		}
		if r.Name == "" {
			fmt.Fprintf(stderr, "error: there is no ready recipe %q (openvibe-link restream recipe list)\n", names[0])
			return 1
		}
	} else {
		data, err := os.ReadFile(names[0])
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if r, err = restream.Parse(data, restream.FromHere, thisMachine(paths)); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
	}
	var places []restream.Place
	for _, p := range strings.Split(*placesArg, ",") {
		if p = strings.TrimSpace(p); p != "" {
			places = append(places, restream.Place{ID: p, Platform: strings.ToLower(p)})
		}
	}
	rec := filepath.Join(paths.StateDir, "recordings")
	m := specs.Read(paths.StateDir)
	plan, err := restream.Make(r, places, restream.Device{Cores: m.CPU.Threads, FreeBytes: int64(m.DiskFreeGB * 1e9), Recordings: rec}, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if hasOwn(r) { // in the notes, so --json says it too
		plan.Notes = append(plan.Notes, ownUnknown)
	}
	if *asJSON {
		b, _ := json.MarshalIndent(struct {
			Recipe restream.Recipe `json:"recipe"`
			Plan   restream.Plan   `json:"plan"`
		}{r, plan}, "", "  ")
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	fmt.Fprintln(stdout, r.Name)
	for _, b := range r.Branches {
		var row []string
		for _, c := range plan.Costs {
			if c.Branch == b.Name {
				row = append(row, c.String())
			}
		}
		fmt.Fprintf(stdout, "  %s: %s\n", b.Name, strings.Join(row, " · "))
	}
	row := []string{fmt.Sprintf("%d ffmpeg, and one small copy for each place", len(plan.Procs))}
	for _, c := range plan.Costs {
		if c.Branch == "" {
			row = append(row, c.String())
		}
	}
	fmt.Fprintf(stdout, "  in all: %s · %s\n", strings.Join(row, " · "), plan.Total)
	for _, n := range plan.Notes {
		fmt.Fprintln(stdout, "  note:", n)
	}
	return 0
}

// ownUnknown is said beside every own command check takes: it was checked for this machine as a machine of one's
// own, because Link cannot tell yet whether a machine is one of OpenVibe's, where no own command may run.
const ownUnknown = "the own command is allowed here as on a machine of your own: Link cannot tell yet whether this is one of OpenVibe's machines, where it would be refused. Nothing runs it yet"

func hasOwn(r restream.Recipe) bool {
	for _, b := range r.Branches {
		for _, bl := range b.Blocks {
			if bl.Type == "own" {
				return true
			}
		}
	}
	return false
}

// thisMachine: a machine that runs other people's jobs, desks or parties (OpenVibe's computer pool) is lent, and runs
// no own command for anybody. Whether it is one of OpenVibe's own machines nothing on it says yet, so Official stays
// false here and check says so beside an own command it takes (ownUnknown).
func thisMachine(paths config.Paths) restream.Machine {
	cfg, err := config.Load(paths.ConfigFile()) // no file: the defaults, a machine of one's own
	if err != nil {
		return restream.Machine{Lent: true} // it cannot tell what this machine is: no own command
	}
	lent := cfg.Worker.ServeOthers || cfg.PartyPool.Enabled
	for _, p := range cfg.Plugins {
		if iso, _ := p.Config["desk_isolation"].(string); iso == "sandbox" {
			lent = true
		}
	}
	return restream.Machine{Lent: lent}
}
