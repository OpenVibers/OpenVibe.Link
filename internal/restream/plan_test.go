package restream

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var (
	when   = time.Date(2027, 1, 1, 20, 15, 5, 0, time.UTC)
	places = []Place{{ID: "Twitch", Platform: "twitch", Key: "live_secret_1"}, {ID: "Kick", Platform: "kick", Key: "sk_secret_2"},
		{ID: "YouTube", Platform: "youtube", Key: "yt-secret-3"}, {ID: "TikTok", Platform: "tiktok", Key: "tt-secret-4"}}
	device = Device{Cores: 8, FreeBytes: 100e9, Recordings: absDir("/home/me/OpenVibe recordings"), UploadKbps: 40000}
)

// absDir is a slash path as an absolute folder on this system: Windows needs a drive, or it is no folder at all.
func absDir(slash string) string {
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(slash)
	}
	return slash
}

// inRecordings is name in the fixture's recordings folder, as ffmpeg is given it.
func inRecordings(name string) string { return "file:" + filepath.Join(device.Recordings, name) }

func mustPlan(t *testing.T, branches string, dev Device) Plan {
	t.Helper()
	r, err := Parse(recipeOf(branches), FromHere, Machine{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := Make(r, places, dev, when)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func count(p Plan, s string) int {
	n := 0
	for _, pr := range p.Procs {
		for _, a := range pr.Args {
			n += strings.Count(a, s)
		}
	}
	return n
}

// feedsOf is each place's feed as "place:proc/out" (proc -1: the feed as it is), in the person's order.
func feedsOf(p Plan) string {
	var s []string
	for _, f := range p.Feeds {
		s = append(s, f.Place+":"+itoa(f.Proc)+"/"+itoa(f.Out))
	}
	return strings.Join(s, " ")
}

func TestPlannerTable(t *testing.T) {
	const send = `{"type": "send", "places": ["*"]}`
	for _, c := range []struct {
		name, branches         string
		procs, encodes, splits int
		feeds                  string
		want                   []string // somewhere in the arguments
	}{
		{"as it is: no ffmpeg at all besides each place's copy", `{"name": "all", "blocks": [{"type": "pass"}, ` + send + `]}`,
			0, 0, 0, "Twitch:-1/0 Kick:-1/0 YouTube:-1/0 TikTok:-1/0", nil},
		{"one encode for everybody", `{"name": "low", "blocks": [{"type": "video", "width": 1280, "height": 720, "kbps": 2500}, ` + send + `]}`,
			1, 1, 0, "Twitch:0/0 Kick:0/0 YouTube:0/0 TikTok:0/0", []string{"scale=1280:720", "2500k", "pipe:3"}},
		{"wide as it is, upright to TikTok: one encode", `{"name": "wide", "blocks": [{"type": "pass"}, ` + send + `]}, {"name": "up", "blocks": [{"type": "crop", "shape": "upright", "at": 0.25}, {"type": "send", "platforms": ["tiktok"]}]}`,
			1, 1, 0, "Twitch:-1/0 Kick:-1/0 YouTube:-1/0 TikTok:0/0", []string{"crop=ih*9/16:ih:(iw-ow)*0.25:0"}},
		{"two branches, the same need: one encode", `{"name": "a", "blocks": [{"type": "video", "height": 720}, {"type": "send", "places": ["Twitch"]}]}, {"name": "b", "blocks": [{"type": "video", "height": 720}, {"type": "send", "places": ["Kick"]}]}`,
			1, 1, 0, "Twitch:0/0 Kick:0/0", []string{"scale=-2:720"}},
		{"two needs: one decode, split, two encodes", `{"name": "a", "blocks": [{"type": "video", "height": 720}, {"type": "send", "places": ["Twitch"]}]}, {"name": "b", "blocks": [{"type": "crop", "shape": "square"}, {"type": "send", "places": ["Kick"]}]}`,
			1, 2, 1, "Twitch:0/0 Kick:0/1", []string{"[0:v:0]split=2[s0][s1]", "pipe:3", "pipe:4"}},
		{"an encode sent and recorded: tee", `{"name": "a", "blocks": [{"type": "text", "text": "Hello #1!", "corner": "bottom-right"}, ` + send + `, {"type": "record", "name": "show", "format": "mp4"}]}`,
			1, 1, 0, "Twitch:0/0 Kick:0/0 YouTube:0/0 TikTok:0/0", []string{"-f", "tee", `[f=mpegts:onfail=abort]pipe:3|[f=mp4:onfail=ignore:movflags=+frag_keyframe+empty_moov+default_base_moof]` + strings.ReplaceAll(inRecordings("show-2027-01-01-201505.mp4"), `\`, `\\`), "drawtext=text=Hello #1!:x=w-tw-10:y=h-th-10"}},
		{"a copy on the disk: copied, not encoded", `{"name": "a", "blocks": [{"type": "pass"}, ` + send + `, {"type": "record", "name": "stream"}]}`,
			1, 0, 0, "Twitch:-1/0 Kick:-1/0 YouTube:-1/0 TikTok:-1/0", []string{inRecordings("stream-2027-01-01-201505.mkv"), "matroska"}},
		{"softer, another track", `{"name": "a", "blocks": [{"type": "sound", "gain_db": -6, "track": 1}, ` + send + `]}`,
			1, 0, 0, "Twitch:0/0 Kick:0/0 YouTube:0/0 TikTok:0/0", []string{"[0:a:1]volume=-6dB[a0_0]", "copy"}},
		{"a delay: its own ffmpeg, the feed held by Link", `{"name": "now", "blocks": [{"type": "video", "height": 720}, {"type": "send", "places": ["Twitch"]}]}, {"name": "later", "blocks": [{"type": "video", "height": 720}, {"type": "delay", "seconds": 30}, {"type": "send", "places": ["Kick"]}]}`,
			2, 2, 0, "Twitch:0/0 Kick:1/0", nil},
		{"a picture on top, from the recordings folder", `{"name": "a", "blocks": [{"type": "picture", "picture": "logo.png", "corner": "top-right"}, ` + send + `]}`,
			1, 1, 0, "Twitch:0/0 Kick:0/0 YouTube:0/0 TikTok:0/0", []string{inRecordings("logo.png"), "overlay=W-w-10:10:eof_action=endall"}},
		{"the graphics encoder when there is one", `{"name": "a", "blocks": [{"type": "video", "codec": "hevc", "height": 720}, ` + send + `]}`,
			1, 0, 0, "Twitch:0/0 Kick:0/0 YouTube:0/0 TikTok:0/0", []string{"hevc_nvenc"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dev := device
			dev.Encoders = []string{"hevc_nvenc"}
			p := mustPlan(t, c.branches, dev)
			if len(p.Procs) != c.procs || count(p, "libx264") != c.encodes || count(p, "[0:v:0]split=") != c.splits || feedsOf(p) != c.feeds {
				t.Fatalf("procs %d encodes %d splits %d feeds %q; want %d %d %d %q\n%q", len(p.Procs), count(p, "libx264"), count(p, "[0:v:0]split="), feedsOf(p), c.procs, c.encodes, c.splits, c.feeds, p.Procs)
			}
			all := ""
			for _, pr := range p.Procs {
				all += "\x00" + strings.Join(pr.Args, "\x00") + "\x00"
				if pr.Args[0] == "sh" || pr.Args[0] == "-c" {
					t.Fatal("a plan runs a shell")
				}
			}
			for _, w := range c.want {
				if !strings.Contains(all, w) {
					t.Errorf("no %q in %q", w, all)
				}
			}
			for _, pl := range places {
				if strings.Contains(all, pl.Key) {
					t.Fatal("a key is in ffmpeg's arguments")
				}
			}
		})
	}
}

func TestPlannerCostsAndNotes(t *testing.T) {
	p := mustPlan(t, `{"name": "wide", "blocks": [{"type": "pass"}, {"type": "send", "places": ["*"]}]}, {"name": "up", "blocks": [{"type": "crop", "shape": "upright"}, {"type": "video", "width": 720, "height": 1280, "kbps": 3000}, {"type": "send", "platforms": ["tiktok"]}, {"type": "record", "name": "up", "floor_gb": 500}]}`, Device{Cores: 1, FreeBytes: 20e9, Recordings: absDir("/r"), UploadKbps: 10000})
	got := map[string]Cost{}
	for _, c := range p.Costs {
		got[c.Branch+"/"+c.Block] = c
	}
	if got["wide/send Twitch"].UploadKbps != 6000 || got["up/send TikTok"].UploadKbps != 3160 || got["up/encode libx264"].CPU != 100 || got["/decode"].CPU != 25 {
		t.Fatalf("costs %+v", p.Costs)
	}
	if p.Total.UploadKbps != 3*6000+3160 {
		t.Fatalf("total %+v", p.Total)
	}
	notes := strings.Join(p.Notes, "\n")
	for _, w := range []string{"up: record up waits: 20.0 GB free, the floor is 500.0 GB", "needs about 2 processor cores, this machine has 1", "sends about 21.2 Mbit/s, this machine measured 10.0 Mbit/s: the last places in your order wait"} {
		if !strings.Contains(notes, w) {
			t.Errorf("no note %q in %q", w, notes)
		}
	}
	if p3 := mustPlan(t, `{"name": "a", "blocks": [{"type": "pass"}, {"type": "record", "name": "x"}]}`, Device{FreeBytes: 100e9}); len(p3.Procs) != 0 || !strings.Contains(strings.Join(p3.Notes, "\n"), "a: record x waits: Link has no recordings folder") {
		t.Fatalf("a recording with no folder: %+v", p3)
	}
	p2 := mustPlan(t, `{"name": "a", "blocks": [{"type": "send", "places": ["Kick"]}]}`, device)
	if len(p2.Notes) != 3 || p2.Notes[0] != "Twitch is in no branch of this recipe: it gets nothing" {
		t.Fatalf("notes %q", p2.Notes)
	}
	if strings.Contains(strings.Join(p.Procs[0].Args, " "), filepath.Join(absDir("/r"), "up-")) {
		t.Fatal("a recording under the free-space floor is still planned")
	}
	// the same need in a second branch costs nothing more: it says whose encode it uses
	p = mustPlan(t, `{"name": "a", "blocks": [{"type": "crop", "shape": "square"}, {"type": "send", "places": ["Twitch"]}]}, {"name": "b", "blocks": [{"type": "crop", "shape": "square"}, {"type": "send", "places": ["Kick"]}]}`, device)
	for _, c := range p.Costs {
		if c.Branch == "b" && c.Block == "crop" && (c.CPU != 0 || c.Shared != "a") {
			t.Fatalf("shared crop %+v", c)
		}
	}
}

func TestPlannerRefusesRoutes(t *testing.T) {
	for _, c := range []struct{ branches, want string }{
		{`{"name": "a", "blocks": [{"type": "send", "places": ["Nowhere"]}]}`, "there is no place named Nowhere"},
		{`{"name": "a", "blocks": [{"type": "send", "places": ["Kick"]}]}, {"name": "b", "blocks": [{"type": "pass"}, {"type": "send", "places": ["Kick"]}]}`, "Kick is sent to by branches a and b: a place gets one stream"},
		{`{"name": "a", "blocks": [{"type": "send", "places": ["*"]}]}, {"name": "b", "blocks": [{"type": "pass"}, {"type": "send", "places": ["*"]}]}`, `only one branch can send to "*"`},
	} {
		r, err := Parse(recipeOf(c.branches), FromHere, Machine{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Make(r, places, device, when); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("got %v, want %q", err, c.want)
		}
	}
}

// TestPlanRunsInRealFFmpeg runs a planned ffmpeg on a made-up feed: two needs from one decode, one of them sent
// (to a local fake place: its pipe) and recorded, the other sent. Nothing leaves this machine.
func TestPlanRunsInRealFFmpeg(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if _, perr := exec.LookPath("ffprobe"); err != nil || perr != nil {
		t.Skip("no ffmpeg or ffprobe")
	}
	dir := filepath.Join(t.TempDir(), "rec|[x]'s")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	feed, err := exec.CommandContext(ctx, ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=15",
		"-f", "lavfi", "-i", "sine=f=440", "-f", "lavfi", "-i", "sine=f=880", "-t", "2", "-map", "0", "-map", "1", "-map", "2",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-f", "mpegts", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.CommandContext(ctx, ff, "-loglevel", "error", "-f", "lavfi", "-i", "color=red:size=32x32", "-frames:v", "1", filepath.Join(dir, "logo.png")).Run(); err != nil {
		t.Fatal(err)
	}
	p := mustPlan(t, `{"name": "up", "blocks": [{"type": "crop", "shape": "upright"}, {"type": "video", "width": 180, "height": 320, "fps": 15, "kbps": 300}, {"type": "text", "text": "Live now!"}, {"type": "sound", "gain_db": -6, "track": 1}, {"type": "send", "places": ["TikTok"]}, {"type": "record", "name": "upright"}]},
		{"name": "wide", "blocks": [{"type": "picture", "picture": "logo.png", "corner": "bottom-left"}, {"type": "send", "places": ["*"]}]}`,
		Device{Cores: 8, FreeBytes: 100e9, Recordings: dir})
	if len(p.Procs) != 1 || p.Procs[0].Outs != 2 {
		t.Fatalf("plan %+v", p.Procs)
	}
	var fakes []*os.File
	for i := range p.Procs[0].Outs {
		f, err := os.Create(filepath.Join(t.TempDir(), "place"+itoa(i)+".ts"))
		if err != nil {
			t.Fatal(err)
		}
		fakes = append(fakes, f)
	}
	cmd := exec.CommandContext(ctx, ff, p.Procs[0].Args...)
	cmd.Stdin, cmd.ExtraFiles = bytes.NewReader(feed), fakes
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %q: %v\n%s", p.Procs[0].Args, err, out)
	}
	probe := func(path string) string {
		out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "stream=codec_type,width,height", "-of", "json", path).Output()
		if err != nil {
			t.Fatalf("ffprobe %s: %v", path, err)
		}
		var v struct{ Streams []map[string]any }
		_ = json.Unmarshal(out, &v)
		s, _ := json.Marshal(v.Streams)
		return string(s)
	}
	for path, want := range map[string]string{
		fakes[0].Name(): `[{"codec_type":"video","height":320,"width":180},{"codec_type":"audio"}]`,
		fakes[1].Name(): `[{"codec_type":"video","height":360,"width":640},{"codec_type":"audio"}]`,
		filepath.Join(dir, "upright-2027-01-01-201505.mkv"): `[{"codec_type":"video","height":320,"width":180},{"codec_type":"audio"}]`,
	} {
		if got := probe(path); got != want {
			t.Errorf("%s: %s, want %s", filepath.Base(path), got, want)
		}
	}
}

// TestPictureInBlockOrder: a picture lies on the picture where its block stands. Before a crop it is cropped with
// the rest; after the crop it lies on what is left. On a 640x360 feed a square crop keeps x 140 to 499, so a 32 px
// logo at the bottom left is gone when the picture comes first and stays when it comes after.
func TestPictureInBlockOrder(t *testing.T) {
	const pic, crop = `{"type": "picture", "picture": "logo.png", "corner": "bottom-left"}`, `{"type": "crop", "shape": "square"}`
	graphOf := func(p Plan) string {
		for i, a := range p.Procs[0].Args {
			if a == "-filter_complex" {
				return p.Procs[0].Args[i+1]
			}
		}
		return ""
	}
	for _, c := range []struct{ blocks, want string }{
		{pic + `, ` + crop, "[0:v:0]null[p0_1];[p0_1][1:v]overlay=10:H-h-10:eof_action=endall,crop=ih:ih:(iw-ow)*0.5:0,null[v0]"},
		{crop + `, ` + pic, "[0:v:0]crop=ih:ih:(iw-ow)*0.5:0,null[p0_1];[p0_1][1:v]overlay=10:H-h-10:eof_action=endall,null[v0]"},
	} {
		p := mustPlan(t, `{"name": "a", "blocks": [`+c.blocks+`, {"type": "send", "places": ["*"]}]}`, device)
		if got := graphOf(p); got != c.want {
			t.Errorf("%s:\n  %s\nwant %s", c.blocks, got, c.want)
		}
	}

	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	feed, err := exec.CommandContext(ctx, ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=blue:size=640x360:rate=15",
		"-t", "1", "-c:v", "libx264", "-preset", "ultrafast", "-f", "mpegts", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.CommandContext(ctx, ff, "-loglevel", "error", "-f", "lavfi", "-i", "color=red:size=32x32", "-frames:v", "1", filepath.Join(dir, "logo.png")).Run(); err != nil {
		t.Fatal(err)
	}
	p := mustPlan(t, `{"name": "first", "blocks": [`+pic+`, `+crop+`, {"type": "record", "name": "first"}]}, {"name": "after", "blocks": [`+crop+`, `+pic+`, {"type": "record", "name": "after"}]}`,
		Device{Cores: 8, FreeBytes: 100e9, Recordings: dir})
	cmd := exec.CommandContext(ctx, ff, p.Procs[0].Args...)
	cmd.Stdin = bytes.NewReader(feed)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %q: %v\n%s", p.Procs[0].Args, err, out)
	}
	red := func(name string) int { // the red pixels of the first frame
		rgb, err := exec.CommandContext(ctx, ff, "-loglevel", "error", "-i", filepath.Join(dir, name+"-2027-01-01-201505.mkv"),
			"-frames:v", "1", "-f", "rawvideo", "-pix_fmt", "rgb24", "pipe:1").Output()
		if err != nil || len(rgb) != 360*360*3 {
			t.Fatalf("%s: %v, %d bytes, want a 360x360 frame", name, err, len(rgb))
		}
		n := 0
		for i := 0; i+2 < len(rgb); i += 3 {
			if rgb[i] > 150 && rgb[i+1] < 100 && rgb[i+2] < 100 {
				n++
			}
		}
		return n
	}
	if n := red("first"); n != 0 {
		t.Errorf("picture, then crop: %d red pixels, want the logo cropped away", n)
	}
	if n := red("after"); n < 500 {
		t.Errorf("crop, then picture: %d red pixels, want the 32x32 logo", n)
	}
}
