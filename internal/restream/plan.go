package restream

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Device is what this machine can do, measured here.
type Device struct {
	Cores      int      // processor cores
	Encoders   []string // graphics encoders ffmpeg may use here: h264_nvenc, hevc_qsv, h264_vaapi …
	UploadKbps int      // measured upload; 0: not measured
	FreeBytes  int64    // free on the disk of Recordings
	Recordings string   // Link's own recordings folder: every file a recipe names is in it
	Source     Picture  // the one feed; zero fields: 1920x1080, 30 fps, 6000 kbit/s
}

type Picture struct{ Width, Height, FPS, Kbps int }

// Plan is what a recipe becomes on this device: the fewest ffmpeg processes, where each place reads, and the costs.
type Plan struct {
	Procs []Proc   `json:"procs"`
	Feeds []Feed   `json:"feeds"` // each place, in the person's order
	Costs []Cost   `json:"costs"` // each block of each branch, and each decode
	Total Cost     `json:"total"`
	Notes []string `json:"notes,omitempty"` // what waits or does not fit, in plain words
}

// Proc is one ffmpeg. It reads the feed (MPEG-TS) on stdin, Delay after it came in; its output k is on fd 3+k.
type Proc struct {
	Delay time.Duration `json:"delay"`
	Args  []string      `json:"args"`
	Outs  int           `json:"outs"`
}

// Feed is where a place reads: output Out of Procs[Proc], or the feed as it is (Proc -1), Delay after it came in.
// Each place still has its own small copy ffmpeg and key relay (sender.go): one place never touches another.
type Feed struct {
	Place  string        `json:"place"`
	Branch string        `json:"branch"`
	Proc   int           `json:"proc"`
	Out    int           `json:"out"`
	Delay  time.Duration `json:"delay"`
}

// Cost is what a block takes on this device: processor in % of one core, graphics encoders, upload, disk, memory.
type Cost struct {
	Branch     string `json:"branch,omitempty"`
	Block      string `json:"block"`
	CPU        int    `json:"cpu_pct,omitempty"`
	GPU        int    `json:"gpu_encoders,omitempty"`
	UploadKbps int    `json:"upload_kbps,omitempty"`
	DiskMBh    int    `json:"disk_mb_per_hour,omitempty"`
	MemMB      int    `json:"memory_mb,omitempty"`
	Shared     string `json:"shared_with,omitempty"` // the branch whose encode this one uses
}

const audioKbps = 160

var formats = map[string][]string{ // format: ffmpeg muxer, extension, muxer options
	"mkv": {"matroska", "mkv"}, "ts": {"mpegts", "ts"}, "flv": {"flv", "flv"},
	"mp4": {"mp4", "mp4", "movflags", "+frag_keyframe+empty_moov+default_base_moof"},
	"hls": {"hls", "m3u8", "hls_time", "4", "hls_list_size", "0"},
}

// need is what branches do to the picture and sound; branches with the same need share one encode.
type need struct {
	key, branch string // branch: the first with this need
	shape       []Block
	encode      bool
	track       int
	gain        float64
	sends       [][2]int // place, branch
	records     []Block
	recBranch   []string
	out         int // the output its places read, or -1: the feed as it is
}

// Make is the planner: pure, no process started and no file touched. places are the person's, in their order.
func Make(r Recipe, places []Place, dev Device, now time.Time) (Plan, error) {
	src := dev.Source
	src.Width, src.Height, src.FPS, src.Kbps = or(src.Width, 1920), or(src.Height, 1080), or(src.FPS, 30), or(src.Kbps, 6000)
	sends, err := route(r, places)
	if err != nil {
		return Plan{}, err
	}
	var p Plan
	groups, order := map[int][]*need{}, []int{}
	for bi, b := range r.Branches {
		n := &need{branch: b.Name, out: -1}
		delay := 0
		for _, bl := range b.Blocks {
			switch bl.Type {
			case "pass":
				n.shape = append(n.shape, bl)
			case "video", "crop", "picture", "text", "own":
				n.shape, n.encode = append(n.shape, bl), true
			case "sound":
				n.shape, n.track, n.gain = append(n.shape, bl), bl.Track, bl.GainDB
			case "delay":
				delay = bl.Seconds
			case "record":
				n.records, n.recBranch = append(n.records, bl), append(n.recBranch, b.Name)
			}
		}
		for _, pi := range sends[bi] {
			n.sends = append(n.sends, [2]int{pi, bi})
		}
		k, _ := json.Marshal(n.shape)
		n.key = string(k)
		if _, ok := groups[delay]; !ok {
			order = append(order, delay)
		}
		costs := p.blockCosts(b.Name, n.shape)
		if i := slices.IndexFunc(groups[delay], func(o *need) bool { return o.key == n.key }); i >= 0 {
			o := groups[delay][i] // the same need: one encode, its sends and records join the first branch's
			o.sends, o.records, o.recBranch = append(o.sends, n.sends...), append(o.records, n.records...), append(o.recBranch, n.recBranch...)
			for j := range costs {
				costs[j].CPU, costs[j].Shared = 0, o.branch
			}
		} else {
			groups[delay] = append(groups[delay], n)
		}
		p.Costs = append(p.Costs, costs...)
		if delay > 0 {
			p.Costs = append(p.Costs, Cost{Branch: b.Name, Block: "delay", MemMB: src.Kbps * delay / 8000})
		}
	}
	for _, delay := range order {
		p.planGroup(r, groups[delay], time.Duration(delay)*time.Second, places, dev, src, now)
	}
	slices.SortStableFunc(p.Feeds, func(a, b Feed) int { return index(places, a.Place) - index(places, b.Place) })
	for _, c := range p.Costs {
		p.Total.CPU, p.Total.GPU, p.Total.UploadKbps = p.Total.CPU+c.CPU, p.Total.GPU+c.GPU, p.Total.UploadKbps+c.UploadKbps
		p.Total.DiskMBh, p.Total.MemMB = p.Total.DiskMBh+c.DiskMBh, p.Total.MemMB+c.MemMB
	}
	for _, pl := range places {
		if !slices.ContainsFunc(p.Feeds, func(f Feed) bool { return f.Place == pl.ID }) {
			p.Notes = append(p.Notes, pl.ID+" is in no branch of this recipe: it gets nothing")
		}
	}
	p.Total.Block = "total"
	if cores := or(dev.Cores, 1); p.Total.CPU > cores*100 {
		p.Notes = append(p.Notes, fmt.Sprintf("needs about %d processor cores, this machine has %d", (p.Total.CPU+99)/100, cores))
	}
	if dev.UploadKbps > 0 && p.Total.UploadKbps > dev.UploadKbps {
		p.Notes = append(p.Notes, fmt.Sprintf("sends about %s, this machine measured %s: the last places in your order wait",
			mbit(p.Total.UploadKbps), mbit(dev.UploadKbps)))
	}
	return p, nil
}

// planGroup is one ffmpeg for every need with the same delay: one decode, one encode for each distinct need, tee
// when an encode goes to more than one output. Needs that keep the picture and only send read the feed as it is.
func (p *Plan) planGroup(r Recipe, needs []*need, delay time.Duration, places []Place, dev Device, src Picture, now time.Time) {
	args := []string{"-hide_banner", "-loglevel", "warning", "-thread_queue_size", "512", "-f", "mpegts", "-i", "pipe:0"}
	var graph, outs []string
	hw, decode, inputs, fd := false, false, 1, 3
	for ni, n := range needs {
		var recs []recordOut
		for i, rb := range n.records {
			if !filepath.IsAbs(dev.Recordings) {
				p.Notes = append(p.Notes, n.recBranch[i]+": record "+rb.Name+" waits: Link has no recordings folder")
			} else if floor := int64(or64(rb.FloorGB, 5) * 1e9); dev.FreeBytes < floor {
				p.Notes = append(p.Notes, fmt.Sprintf("%s: record %s waits: %.1f GB free, the floor is %.1f GB", n.recBranch[i], rb.Name, float64(dev.FreeBytes)/1e9, float64(floor)/1e9))
			} else {
				recs = append(recs, recordFile(dev.Recordings, rb, now))
				recs[len(recs)-1].branch = n.recBranch[i]
			}
		}
		label, kbps, pic := strconv.Itoa(ni), src.Kbps, src
		vmap, amap := "0:v:0", "0:a:"+strconv.Itoa(n.track)+"?"
		filtered, piped := n.gain != 0, len(n.sends) > 0 && (n.encode || n.track != 0 || n.gain != 0)
		dests := len(recs)
		if piped {
			dests++
		}
		if dests == 0 {
			p.feeds(r, n, places, -1, delay, kbps)
			continue
		}
		if n.encode {
			decode = true
			var video Block
			// v is the picture's chain in block order: a picture block ends the chain so far in a label and lays
			// itself on it, and the blocks after it go on from the overlay, so a crop after it crops the picture too.
			v, chain := "[0:v:0]", []string{}
			for _, b := range n.shape {
				switch b.Type {
				case "crop":
					w := map[string]string{"upright": "ih*9/16", "square": "ih"}[b.Shape]
					at := 0.5
					if b.At != nil {
						at = *b.At
					}
					chain = append(chain, "crop="+w+":ih:(iw-ow)*"+strconv.FormatFloat(at, 'f', -1, 64)+":0")
					pic.Width = map[string]int{"upright": pic.Height * 9 / 16, "square": pic.Height}[b.Shape]
				case "video":
					video = b
					if b.Width > 0 || b.Height > 0 {
						chain = append(chain, "scale="+strconv.Itoa(or(b.Width, -2))+":"+strconv.Itoa(or(b.Height, -2)))
						w, h := or(b.Width, pic.Width*b.Height/pic.Height), or(b.Height, pic.Height*b.Width/pic.Width)
						pic.Width, pic.Height = w, h
					}
					if b.FPS > 0 {
						chain, pic.FPS = append(chain, "fps="+strconv.Itoa(b.FPS)), b.FPS
					}
				case "own":
					chain = append(chain, b.Filter)
				case "text":
					x, y := corner(b.Corner, "w-tw-10", "h-th-10")
					chain = append(chain, "drawtext=text="+b.Text+":x="+x+":y="+y+":fontsize=h/20:fontcolor=white:box=1:boxcolor=black@0.5")
				case "picture": // Link's recordings folder only: Parse allows a bare file name, nothing else
					args = append(args, "-loop", "1", "-i", "file:"+filepath.Join(dev.Recordings, b.Picture))
					x, y := corner(b.Corner, "W-w-10", "H-h-10")
					in := "[p" + label + "_" + strconv.Itoa(inputs) + "]"
					v += strings.Join(append(chain, "null"), ",") + in + ";" + in + "[" + strconv.Itoa(inputs) + ":v]"
					chain = []string{"overlay=" + x + ":" + y + ":eof_action=endall"}
					inputs++
				}
			}
			encoder := pick264(or(video.Codec, "h264"), dev.Encoders)
			v, vmap = v+strings.Join(append(chain, "null"), ","), "[v"+label+"]"
			if strings.HasSuffix(encoder, "_vaapi") {
				v, hw = v+",format=nv12,hwupload", true
			}
			graph = append(graph, v+vmap)
			if filtered {
				graph = append(graph, "[0:a:"+strconv.Itoa(n.track)+"]volume="+db(n.gain)+"[a"+label+"]")
				amap = "[a" + label + "]"
			}
			vk := or(video.Kbps, 4500)
			kbps = vk + audioKbps
			o := append(append([]string{"-map", vmap}, encodeArgs(encoder, vk, or(pic.FPS, 30))...), "-map", amap, "-c:a", "aac", "-b:a", "160k", "-ar", "48000", "-ac", "2")
			var tee []string
			if piped {
				tee, n.out, fd = append(tee, "[f=mpegts:onfail=abort]pipe:"+strconv.Itoa(fd)), fd-3, fd+1
			}
			for _, rec := range recs {
				tee = append(tee, "["+strings.Join(append([]string{"f=" + rec.muxer[0], "onfail=ignore"}, pairs(rec.muxer[1:], "=")...), ":")+"]"+teeEscape(rec.path))
			}
			if dests == 1 && !piped {
				o = append(append(o, "-f", recs[0].muxer[0]), append(pairs(recs[0].muxer[1:], ""), recs[0].path)...)
			} else if dests == 1 {
				o = append(o, "-f", "mpegts", "pipe:"+strconv.Itoa(fd-1))
			} else {
				o = append(o, "-flags", "+global_header", "-f", "tee", strings.Join(tee, "|"))
			}
			outs = append(outs, o...)
			c := Cost{Branch: n.branch, Block: "encode " + encoder}
			if strings.Contains(encoder, "_") {
				c.CPU, c.GPU = 5, 1
			} else {
				c.CPU = pixels(pic) * 100 * map[string]int{"libx264": 1, "libx265": 3, "libsvtav1": 2}[encoder] / (1280 * 720 * 30)
			}
			p.Costs = append(p.Costs, c)
		} else { // the picture as it is: copying costs almost nothing, so each output is its own
			if filtered {
				labels := ""
				for i := range dests {
					labels += "[a" + label + "_" + strconv.Itoa(i) + "]"
				}
				if dests > 1 {
					labels = ",asplit=" + strconv.Itoa(dests) + labels
				}
				graph = append(graph, "[0:a:"+strconv.Itoa(n.track)+"]volume="+db(n.gain)+labels)
			}
			audio := func(i int) []string {
				if filtered {
					return []string{"-map", "[a" + label + "_" + strconv.Itoa(i) + "]", "-c:a", "aac", "-b:a", "160k"}
				}
				return []string{"-map", amap, "-c:a", "copy"}
			}
			i := 0
			if piped {
				outs = append(append(append(outs, "-map", vmap, "-c:v", "copy"), audio(i)...), "-f", "mpegts", "pipe:"+strconv.Itoa(fd))
				n.out, fd, i = fd-3, fd+1, i+1
			}
			for _, rec := range recs {
				outs = append(append(append(outs, "-map", vmap, "-c:v", "copy"), audio(i)...), append(append([]string{"-f", rec.muxer[0]}, pairs(rec.muxer[1:], "")...), rec.path)...)
				i++
			}
		}
		p.feeds(r, n, places, len(p.Procs), delay, kbps)
		for _, rec := range recs {
			p.Costs = append(p.Costs, Cost{Branch: rec.branch, Block: "record", DiskMBh: kbps * 3600 / 8000})
		}
	}
	if len(outs) == 0 {
		return
	}
	if hw {
		args = append([]string{"-hide_banner", "-loglevel", "warning", "-vaapi_device", "/dev/dri/renderD128"}, args[3:]...)
	}
	if len(graph) > 0 {
		args = append(args, "-filter_complex", splitShared(graph))
	}
	if decode {
		p.Costs = append(p.Costs, Cost{Block: "decode", CPU: pixels(src) * 25 / (1920 * 1080 * 30)})
	}
	p.Procs = append(p.Procs, Proc{Delay: delay, Args: append(args, outs...), Outs: fd - 3})
}

// feeds says where each place of n reads: output n.out of Procs[proc], or the feed as it is, delay after it came in.
// Each place costs its own small copy ffmpeg and what it sends.
func (p *Plan) feeds(r Recipe, n *need, places []Place, proc int, delay time.Duration, kbps int) {
	for _, s := range n.sends {
		branch := r.Branches[s[1]].Name
		p.Costs = append(p.Costs, Cost{Branch: branch, Block: "send " + places[s[0]].ID, CPU: 1, UploadKbps: kbps})
		f := Feed{Place: places[s[0]].ID, Branch: branch, Proc: -1, Delay: delay}
		if n.out >= 0 {
			f.Proc, f.Out, f.Delay = proc, n.out, 0
		}
		p.Feeds = append(p.Feeds, f)
	}
}

// splitShared decodes the picture once: every chain that reads [0:v:0] gets its own copy of it from one split.
func splitShared(graph []string) string {
	var readers []int
	for i, g := range graph {
		if strings.HasPrefix(g, "[0:v:0]") {
			readers = append(readers, i)
		}
	}
	if len(readers) > 1 {
		head := "[0:v:0]split=" + strconv.Itoa(len(readers))
		for k, i := range readers {
			head += "[s" + strconv.Itoa(k) + "]"
			graph[i] = "[s" + strconv.Itoa(k) + "]" + strings.TrimPrefix(graph[i], "[0:v:0]")
		}
		graph = append([]string{head}, graph...)
	}
	return strings.Join(graph, ";")
}

// route says which branch sends to which place: names first, then platforms, then "*" for the places left.
func route(r Recipe, places []Place) ([][]int, error) {
	owner := make([]int, len(places))
	for i := range owner {
		owner[i] = -1
	}
	take := func(bi, pi int) error {
		if owner[pi] >= 0 && owner[pi] != bi {
			return fmt.Errorf("%s is sent to by branches %s and %s: a place gets one stream", places[pi].ID, r.Branches[owner[pi]].Name, r.Branches[bi].Name)
		}
		owner[pi] = bi
		return nil
	}
	star := -1
	for pass := range 3 {
		for bi, b := range r.Branches {
			for _, bl := range b.Blocks {
				if bl.Type != "send" {
					continue
				}
				for _, name := range bl.Places {
					if pass == 0 && name != "*" {
						pi := index(places, name)
						if pi < 0 {
							return nil, fmt.Errorf("branch %s: there is no place named %s", b.Name, name)
						}
						if err := take(bi, pi); err != nil {
							return nil, err
						}
					} else if pass == 2 && name == "*" {
						if star >= 0 && star != bi {
							return nil, fmt.Errorf(`only one branch can send to "*", every place left`)
						}
						star = bi
						for pi := range places {
							if owner[pi] < 0 {
								owner[pi] = bi
							}
						}
					}
				}
				for _, pl := range bl.Platforms {
					for pi := range places {
						if pass == 1 && owner[pi] < 0 && strings.EqualFold(places[pi].Platform, pl) {
							owner[pi] = bi
						}
					}
				}
			}
		}
	}
	out := make([][]int, len(r.Branches))
	for pi, bi := range owner {
		if bi >= 0 {
			out[bi] = append(out[bi], pi)
		}
	}
	return out, nil
}

// blockCosts are the filters' own costs; the encode they need is a row of its own.
func (p *Plan) blockCosts(branch string, shape []Block) []Cost {
	var out []Cost
	for _, b := range shape {
		if b.Type == "pass" {
			out = append(out, Cost{Branch: branch, Block: "pass"})
			continue
		}
		cpu := map[string]int{"crop": 2, "video": 3, "picture": 3, "text": 3, "sound": 2, "own": 10}[b.Type]
		out = append(out, Cost{Branch: branch, Block: b.Type, CPU: cpu})
	}
	return out
}

type recordOut struct {
	path, branch string
	muxer        []string
}

// recordFile is a file in Link's recordings folder whose name says when it began, in UTC. "file:" keeps ffmpeg from
// reading a folder's name as a protocol.
func recordFile(dir string, b Block, now time.Time) recordOut {
	f := formats[or(b.Format, "mkv")]
	return recordOut{path: "file:" + filepath.Join(dir, b.Name+"-"+now.UTC().Format("2006-01-02-150405")+"."+f[1]), muxer: append([]string{f[0]}, f[2:]...)}
}

// pick264 is the graphics encoder for codec if this device has one, else the processor's.
func pick264(codec string, have []string) string {
	for _, hw := range []string{"_nvenc", "_qsv", "_vaapi"} {
		if slices.Contains(have, codec+hw) {
			return codec + hw
		}
	}
	return map[string]string{"h264": "libx264", "hevc": "libx265", "av1": "libsvtav1"}[codec]
}

func encodeArgs(enc string, kbps, fps int) []string {
	k := strconv.Itoa(kbps) + "k"
	a := []string{"-c:v", enc, "-b:v", k, "-maxrate", k, "-bufsize", strconv.Itoa(kbps*2) + "k", "-g", strconv.Itoa(fps * 2)}
	switch enc {
	case "libx264", "libx265":
		a = append(a, "-preset", "veryfast", "-tune", "zerolatency")
	case "libsvtav1":
		a = append(a, "-preset", "10")
	}
	if !strings.HasSuffix(enc, "_vaapi") {
		a = append(a, "-pix_fmt", "yuv420p")
	}
	return a
}

func corner(c, right, bottom string) (string, string) {
	x, y := "10", "10"
	if strings.HasSuffix(c, "right") {
		x = right
	}
	if strings.HasPrefix(c, "bottom") {
		y = bottom
	}
	return x, y
}

// teeEscape makes a path one slave of ffmpeg's tee muxer: its own separators and quotes lose their meaning.
func teeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `'`, `\'`, `|`, `\|`, `[`, `\[`, `]`, `\]`).Replace(s)
}

func pairs(kv []string, sep string) []string {
	var out []string
	for i := 0; i+1 < len(kv); i += 2 {
		if sep == "" {
			out = append(out, "-"+kv[i], kv[i+1])
		} else {
			out = append(out, kv[i]+sep+kv[i+1])
		}
	}
	return out
}

func index(places []Place, id string) int {
	return slices.IndexFunc(places, func(p Place) bool { return p.ID == id })
}

func pixels(p Picture) int { return or(p.Width, 1920) * or(p.Height, 1080) * or(p.FPS, 30) }

func or[T int | string](v, d T) T {
	var zero T
	if v == zero {
		return d
	}
	return v
}

func or64(v, d float64) float64 {
	if v == 0 {
		return d
	}
	return v
}

func mbit(kbps int) string { return strconv.FormatFloat(float64(kbps)/1000, 'f', 1, 64) + " Mbit/s" }

func db(g float64) string { return strconv.FormatFloat(g, 'f', -1, 64) + "dB" }

// String is a cost in plain words, for the row of blocks: "crop 2% of a core", "send Kick 6.0 Mbit/s up".
func (c Cost) String() string {
	var parts []string
	if c.Shared != "" {
		return c.Block + ": shares " + c.Shared + "'s encode"
	}
	if c.CPU > 0 {
		parts = append(parts, strconv.Itoa(c.CPU)+"% of a core")
	}
	if c.GPU > 0 {
		parts = append(parts, strconv.Itoa(c.GPU)+" graphics encoder")
	}
	if c.UploadKbps > 0 {
		parts = append(parts, mbit(c.UploadKbps)+" up")
	}
	if c.DiskMBh > 0 {
		parts = append(parts, strconv.FormatFloat(float64(c.DiskMBh)/1000, 'f', 1, 64)+" GB an hour")
	}
	if c.MemMB > 0 {
		parts = append(parts, strconv.Itoa(c.MemMB)+" MB memory")
	}
	if len(parts) == 0 {
		return c.Block
	}
	return c.Block + ": " + strings.Join(parts, ", ")
}
