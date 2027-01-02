package restream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"time"
)

// Crop is the recipe's "upright or square with a placed crop" block (docs/restream.md, "A place's shape"): what
// OpenRestream's heartbeat names in a place's destination.shape, made here with the same filter as OpenRestream's own
// worker (workers/restream/ffmpeg-args.js shapeFilter), so a place looks the same from either. This machine has no
// room limit for it: every shape it can make in time is made, once for all the places that ask for the same one.
type Crop struct {
	Shape                string  // upright or square
	Fit                  string  // crop, or blurred_sides: the whole picture over its own blurred copy
	X, Y                 float64 // where the crop sits, 0 (left, top) to 1; below 0: the middle, as OpenRestream leaves it
	Width, Height        int     // 720x1280 or 1080x1920 upright, 720x720 or 1080x1080 square
	FPS                  int     // 0 keeps the source's rate
	VideoKbps, AudioKbps int
	X264                 string // libx264's preset
	GOP                  int
}

// heartShape is a heartbeat output's destination.shape (server/api/own-machines.js, ffmpeg-args.js shapeOf).
type heartShape struct {
	Picture   string   `json:"picture"`
	Fit       string   `json:"fit"`
	CropX     *float64 `json:"crop_x"` // 0 to 100, null: the middle
	CropY     *float64 `json:"crop_y"`
	Width     int      `json:"width"`
	Height    int      `json:"height"`
	FPS       int      `json:"fps"`
	VideoKbps int      `json:"video_kbps"`
	AudioKbps int      `json:"audio_kbps"`
	Preset    string   `json:"encoder_preset"`
	GOP       int      `json:"keyframe_frames"`
}

var x264Presets = []string{"ultrafast", "superfast", "veryfast", "faster", "fast", "medium", "slow"}

// cropOf is the block for a heartbeat's shape, or nil for the picture as it is. A shape this machine cannot make
// exactly is refused in plain words: that place is never sent in another shape than the one it asked for.
func cropOf(raw json.RawMessage) (*Crop, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var h heartShape
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, errors.New("OpenRestream named a shape for this place that Link cannot read")
	}
	if h.Picture == "" || h.Picture == "as_is" {
		return nil, nil
	}
	bad := func(what string) (*Crop, error) {
		return nil, errors.New("this place asks for a shape Link does not make (" + what + ")")
	}
	sizes := map[string][][2]int{"upright": {{720, 1280}, {1080, 1920}}, "square": {{720, 720}, {1080, 1080}}}[h.Picture]
	if sizes == nil {
		return bad("the picture " + strconv.Quote(h.Picture))
	}
	if h.Fit == "" {
		h.Fit = "crop"
	}
	if h.Fit != "crop" && h.Fit != "blurred_sides" {
		return bad("the fit " + strconv.Quote(h.Fit))
	}
	if !slices.Contains(sizes, [2]int{h.Width, h.Height}) {
		return bad(fmt.Sprintf("%dx%d", h.Width, h.Height))
	}
	at := func(v *float64) (float64, bool) {
		if v == nil {
			return -1, true
		}
		return *v / 100, *v >= 0 && *v <= 100
	}
	x, okX := at(h.CropX)
	y, okY := at(h.CropY)
	if !okX || !okY {
		return bad("a crop outside the picture")
	}
	if h.FPS < 0 || h.FPS > 60 || h.VideoKbps < 100 || h.VideoKbps > 20000 || h.AudioKbps < 32 || h.AudioKbps > 320 {
		return bad("its rate or bitrate")
	}
	if !slices.Contains(x264Presets, h.Preset) {
		return bad("the encoder preset " + strconv.Quote(h.Preset))
	}
	if h.GOP == 0 {
		h.GOP = 60
	}
	if h.GOP < 1 || h.GOP > 600 {
		return bad("its keyframes")
	}
	return &Crop{Shape: h.Picture, Fit: h.Fit, X: x, Y: y, Width: h.Width, Height: h.Height, FPS: h.FPS,
		VideoKbps: h.VideoKbps, AudioKbps: h.AudioKbps, X264: h.Preset, GOP: h.GOP}, nil
}

// key is the same for two places that get the very same picture and sound: they share one encode.
func (c Crop) key() string { return fmt.Sprintf("shape %+v", c) }

// filter is OpenRestream's shapeFilter for this block, character for character.
func (c Crop) filter() string {
	W, H := strconv.Itoa(c.Width), strconv.Itoa(c.Height)
	if c.Fit == "blurred_sides" {
		// The blurred copy is made from a picture a sixteenth of the size and scaled up: never blurred at full size.
		w, h := strconv.Itoa(2*int(math.Round(float64(c.Width)/32))), strconv.Itoa(2*int(math.Round(float64(c.Height)/32)))
		return "split=2[bg][fg];[bg]scale=" + w + ":" + h + ":force_original_aspect_ratio=increase,crop=" + w + ":" + h +
			",boxblur=4:2,scale=" + W + ":" + H + "[b];[fg]scale=" + W + ":" + H +
			":force_original_aspect_ratio=decrease:force_divisible_by=2[f];[b][f]overlay=(W-w)/2:(H-h)/2,setsar=1"
	}
	w, h := "min(iw,ih)", "min(iw,ih)"
	if c.Shape == "upright" {
		w, h = "min(iw,ih*9/16)", "min(ih,iw*16/9)"
	}
	num := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	x, y := "'(iw-ow)*0.5'", "'(ih-oh)/2'"
	if c.X >= 0 {
		x = "'(iw-ow)*" + num(c.X) + "'"
	}
	if c.Y >= 0 {
		y = "'(ih-oh)*" + num(c.Y) + "'"
	}
	return "crop=w='2*trunc(" + w + "/2)':h='2*trunc(" + h + "/2)':x=" + x + ":y=" + y + ",scale=" + W + ":" + H + ",setsar=1"
}

// encoding is this block's encode, for encoder().
func (c Crop) encoding() encoding {
	v := strconv.Itoa(c.VideoKbps) + "k"
	e := encoding{video: v, maxrate: v, bufsize: v, audio: strconv.Itoa(c.AudioKbps) + "k", x264: c.X264, vf: c.filter(), gop: strconv.Itoa(c.GOP)}
	if c.FPS > 0 {
		e.fps = strconv.Itoa(c.FPS)
	}
	return e
}

// cropArgs is the one encode of this block: MPEG-TS from the source on stdin, the shaped picture on stdout.
func (s *Sender) cropArgs(c Crop) []string {
	return s.encodeWith([]string{"-f", "mpegts", "-i", "pipe:0"}, c.encoding(), toPipe...)
}

// trialLength is how much picture the test encode makes before a shape is sent; Options.trialFor in tests.
const trialLength = 4 * time.Second

// tooSlow is a test encode this machine made slower than it plays: the words the person sees.
type tooSlow string

func (t tooSlow) Error() string { return string(t) }

type trial struct {
	done  chan struct{}
	err   error
	again bool // the place that ran it ended first: not measured, so a place still waiting runs it again
}

// fits is the one short test encode of a block on this machine, before any place is sent in it: a made-up 1080p
// picture at the block's rate through the very same encode, into nothing. Made slower than it plays, the machine
// says so and that place is not sent; the other places never wait for it. Each block is tried once for the Sender.
func (s *Sender) fits(ctx context.Context, c Crop) error {
	if s.opt.trialFor < 0 {
		return nil
	}
	length := s.opt.trialFor
	if length == 0 {
		length = trialLength
	}
	s.mu.Lock()
	if s.trials == nil {
		s.trials = map[string]*trial{}
	}
	t, tried := s.trials[c.key()]
	if !tried {
		t = &trial{done: make(chan struct{})}
		s.trials[c.key()] = t
	}
	s.mu.Unlock()
	if !tried {
		t.err = s.try(ctx, c, length)
		if ctx.Err() != nil {
			s.mu.Lock()
			t.again = true
			delete(s.trials, c.key())
			s.mu.Unlock()
		}
		close(t.done)
	}
	select {
	case <-t.done:
		if t.again && ctx.Err() == nil {
			return s.fits(ctx, c)
		}
		return t.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Sender) try(ctx context.Context, c Crop, length time.Duration) error {
	rate := c.FPS
	if rate == 0 {
		rate = 30
	}
	in := []string{"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=" + strconv.Itoa(rate), "-t", strconv.FormatFloat(length.Seconds(), 'f', -1, 64)}
	args := s.encodeWith(in, c.encoding(), "-f", "null", "-") // the test picture goes nowhere
	start := time.Now()
	err := s.ffmpeg(ctx, args, nil, nil, nil, func(r io.Reader) { _, _ = io.Copy(io.Discard, r) })
	took := time.Since(start)
	if err != nil {
		return errors.New("this machine could not make the " + c.Shape + " picture: " + err.Error())
	}
	if took > length {
		return tooSlow(fmt.Sprintf("this machine is too slow to make the %s picture (%s of it took %s). This place is not sent, "+
			"rather than sent in another shape; a lower quality or the graphics encoder may fit", c.Shape,
			length.Round(100*time.Millisecond), took.Round(100*time.Millisecond)))
	}
	return nil
}
