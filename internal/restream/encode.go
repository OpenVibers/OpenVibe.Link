package restream

import (
	"context"
	"strconv"
	"sync"
)

// preset is one of OpenRestream's quality presets (workers/restream/ffmpeg-args.js QUALITY_PRESETS), with the same
// numbers, so a place gets the same picture from this machine as from OpenVibe's server.
type preset struct {
	video, maxrate, bufsize, audio, x264 string
	width, height                        int // 0: the source's size
}

var presets = map[string]preset{
	"low":    {video: "1500k", maxrate: "1800k", bufsize: "1500k", audio: "96k", x264: "ultrafast", width: 1280, height: 720},
	"medium": {video: "2500k", maxrate: "3000k", bufsize: "2500k", audio: "128k", x264: "ultrafast", width: 1280, height: 720},
	"high":   {video: "4000k", maxrate: "4500k", bufsize: "4000k", audio: "160k", x264: "superfast", width: 1280, height: 720},
	"ultra":  {video: "6000k", maxrate: "6500k", bufsize: "6000k", audio: "192k", x264: "veryfast"},
}

// Needs are the qualities a place may ask for besides "" (the picture as it is), for the command line and the panel.
var Needs = []string{"low", "medium", "high", "ultra"}

const (
	fps          = "30"
	gop          = "60"
	vaapiDevice  = "/dev/dri/renderD128" // ov-desk's and `desk check`'s render node
	x264Defaults = 2                     // OpenRestream's -threads for each encode
)

// feeds is what the places of one run read: the source as it is, and one encode for each need that some place has
// right now. The encode starts with the first place that needs it and stops with the last.
type feeds struct {
	s      *Sender
	ctx    context.Context
	source *hub
	mu     sync.Mutex
	enc    map[string]*encode
	procs  sync.WaitGroup // this run's source and encodes, for wait
}

type encode struct {
	out   *hub
	users int
	stop  context.CancelFunc
}

func newHub() *hub { return &hub{subs: map[chan []byte]bool{}} }

// feeds starts the one ffmpeg that reads the source, for as long as ctx.
func (s *Sender) feeds(ctx context.Context, src Source) *feeds {
	f := &feeds{s: s, ctx: ctx, source: newHub(), enc: map[string]*encode{}}
	input := append(append([]string(nil), src.Input...), "-i", src.URL)
	if src.Open != nil {
		input = []string{"-f", "flv", "-i", "pipe:0"}
	}
	args := append(append([]string{"-hide_banner", "-loglevel", "warning"}, input...),
		"-map", "0:v:0", "-map", "0:a:0?", "-c", "copy", "-f", "mpegts", "pipe:1")
	f.start(func() { s.keep(ctx, args, src.Open, nil, f.source) })
	return f
}

// start runs one loop of these feeds, counted for wait and for the own worker's procs.
func (f *feeds) start(loop func()) {
	f.s.procs.Add(1)
	f.procs.Add(1)
	go func() { defer f.s.procs.Done(); defer f.procs.Done(); loop() }()
}

// wait is until the source and every encode have stopped, with their ffmpegs: after their ctx ends.
func (f *feeds) wait() { f.procs.Wait() }

// take gives a place the feed for its need (or its shape), and a release for when the place is done with it. Every
// place with the same need, or the same shape, shares one encode, which reads the source once.
func (f *feeds) take(p Place) (*hub, func()) {
	need, args := p.Need, func() []string { return f.s.encodeArgs(p.Need) }
	if p.Crop != nil {
		c := *p.Crop
		need, args = c.key(), func() []string { return f.s.cropArgs(c) }
	}
	if need == "" {
		return f.source, func() {}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	e := f.enc[need]
	if e == nil {
		ctx, cancel := context.WithCancel(f.ctx)
		e = &encode{out: newHub(), stop: cancel}
		f.enc[need] = e
		f.start(func() { f.s.keep(ctx, args(), nil, f.source, e.out) })
	}
	e.users++
	var once sync.Once
	return e.out, func() {
		once.Do(func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			if e.users--; e.users == 0 {
				e.stop()
				delete(f.enc, need)
			}
		})
	}
}

// encodeArgs is one extra encode: MPEG-TS from the source on stdin, the preset's picture and sound on stdout.
func (s *Sender) encodeArgs(need string) []string {
	p := presets[need]
	e := encoding{video: p.video, maxrate: p.maxrate, bufsize: p.bufsize, audio: p.audio, x264: p.x264, fps: fps, gop: gop}
	if p.width > 0 {
		w, h := strconv.Itoa(p.width), strconv.Itoa(p.height)
		e.vf = "scale=" + w + ":" + h + ":force_original_aspect_ratio=decrease,pad=" + w + ":" + h + ":(ow-iw)/2:(oh-ih)/2"
	}
	return s.encodeWith([]string{"-f", "mpegts", "-i", "pipe:0"}, e, toPipe...)
}

// toPipe is an encode's output to the places that read it: MPEG-TS on stdout, at once.
var toPipe = []string{"-muxdelay", "0", "-muxpreload", "0", "-flush_packets", "1", "-f", "mpegts", "pipe:1"}

// encoding is one encode's picture and sound: a quality preset or a shape (shape.go).
type encoding struct {
	video, maxrate, bufsize, audio, x264 string
	vf                                   string // the picture's filter, "" for none
	fps, gop                             string // fps "" keeps the source's rate
}

// encodeWith is one encode from in to out. The GPU (h264_vaapi) when `desk check` reports "encoder": "vaapi", else
// libx264 on at most Options.Threads threads.
func (s *Sender) encodeWith(in []string, e encoding, out ...string) []string {
	vaapi := s.opt.Encoder == "vaapi"
	a := []string{"-hide_banner", "-loglevel", "warning"}
	if vaapi {
		a = append(a, "-vaapi_device", vaapiDevice)
	}
	a = append(append(a, in...), "-map", "0:v:0")
	if vaapi {
		vf := "format=nv12,hwupload"
		if e.fps != "" {
			vf = "fps=" + e.fps + "," + vf
		}
		if e.vf != "" {
			vf = e.vf + "," + vf
		}
		a = append(a, "-vf", vf, "-c:v", "h264_vaapi", "-rc_mode", "CBR", "-b:v", e.video, "-maxrate", e.maxrate,
			"-bufsize", e.bufsize, "-g", e.gop, "-bf", "0")
	} else {
		threads := s.opt.Threads
		if threads <= 0 {
			threads = x264Defaults
		}
		a = append(a, "-c:v", "libx264", "-preset", e.x264, "-tune", "zerolatency", "-b:v", e.video, "-minrate", e.video,
			"-maxrate", e.maxrate, "-bufsize", e.bufsize, "-g", e.gop, "-keyint_min", e.gop, "-sc_threshold", "0",
			"-flags", "+cgop", "-pix_fmt", "yuv420p", "-threads", strconv.Itoa(threads), "-x264-params", "nal-hrd=cbr:force-cfr=1")
		if e.vf != "" {
			a = append(a, "-vf", e.vf)
		}
		if e.fps != "" {
			a = append(a, "-r", e.fps, "-fps_mode", "cfr")
		}
	}
	a = append(a, "-map", "0:a:0?", "-c:a", "aac", "-b:a", e.audio, "-ar", "48000", "-ac", "2")
	return append(a, out...)
}
