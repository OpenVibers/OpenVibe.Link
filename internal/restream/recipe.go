package restream

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Recipe is what this machine does with the one feed (docs/restream.md, "Recipes"): branches of blocks, as data.
type Recipe struct {
	Version  int      `json:"version"`
	Name     string   `json:"name"`
	Branches []Branch `json:"branches"`
}

type Branch struct {
	Name   string  `json:"name"`
	Blocks []Block `json:"blocks"`
}

// Block is one step. Which fields a type may have is in blockFields; Parse refuses every other one.
type Block struct {
	Type      string   `json:"type"`
	Width     int      `json:"width,omitempty"`
	Height    int      `json:"height,omitempty"`
	FPS       int      `json:"fps,omitempty"`
	Codec     string   `json:"codec,omitempty"`
	Kbps      int      `json:"kbps,omitempty"`
	Shape     string   `json:"shape,omitempty"`
	At        *float64 `json:"at,omitempty"`
	Picture   string   `json:"picture,omitempty"`
	Text      string   `json:"text,omitempty"`
	Corner    string   `json:"corner,omitempty"`
	GainDB    float64  `json:"gain_db,omitempty"`
	Track     int      `json:"track,omitempty"`
	Seconds   int      `json:"seconds,omitempty"`
	Name      string   `json:"name,omitempty"`
	Format    string   `json:"format,omitempty"`
	FloorGB   float64  `json:"floor_gb,omitempty"`
	Places    []string `json:"places,omitempty"`
	Platforms []string `json:"platforms,omitempty"`
	Filter    string   `json:"filter,omitempty"`
}

var blockFields = map[string][]string{
	"pass":    {},
	"video":   {"width", "height", "fps", "codec", "kbps"},
	"crop":    {"shape", "at"},
	"picture": {"picture", "corner"},
	"text":    {"text", "corner"},
	"sound":   {"gain_db", "track"},
	"delay":   {"seconds"},
	"record":  {"name", "format", "floor_gb"},
	"send":    {"places", "platforms"},
	"own":     {"filter"},
}

var later = map[string]string{
	"captions": "captions made here come later: they need Link's speech part",
	"chat":     "the one chat on top comes later: it needs OpenRestream's chat relay",
}

// From is the way a recipe came in. Only Here (Link's panel or its config file on this machine) may hold "own".
type From int

const (
	FromHere   From = iota // Link's own panel or config file, on this machine
	FromWeb                // OpenVibe's pages or API
	FromShared             // a recipe shared on OpenVibe
)

// Machine is what this machine is. An official machine (OpenVibe's) or a lent one (serving other people) runs no own command.
type Machine struct{ Official, Lent bool }

var (
	nameRe     = regexp.MustCompile(`^[\pL\pN][\pL\pN _.-]{0,39}$`)
	fileRe     = regexp.MustCompile(`^[\pL\pN][\pL\pN_-]{0,39}$`)
	pictureRe  = regexp.MustCompile(`^[\pL\pN][\pL\pN_-]{0,59}\.(png|jpg|jpeg)$`)
	wordsRe    = regexp.MustCompile(`^[\pL\pN .!?#@()&+-]{1,80}$`) // nothing a filter graph reads as syntax
	platformRe = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
)

var inSet = func(v string, set ...string) bool { return slices.Contains(set, v) }

// Parse reads a recipe strictly: an unknown block or field, a value out of range or an own command from the wrong
// way in is refused, in plain words.
func Parse(data []byte, from From, m Machine) (Recipe, error) {
	var raw struct {
		Version  int    `json:"version"`
		Name     string `json:"name"`
		Branches []struct {
			Name   string            `json:"name"`
			Blocks []json.RawMessage `json:"blocks"`
		} `json:"branches"`
	}
	if err := strict(data, &raw); err != nil {
		return Recipe{}, fmt.Errorf("this is not a recipe: %v", err)
	}
	if raw.Version != 1 {
		return Recipe{}, fmt.Errorf("this recipe is version %d: this Link reads version 1", raw.Version)
	}
	if !nameRe.MatchString(raw.Name) {
		return Recipe{}, errors.New("a recipe needs a name of 1 to 40 letters, digits, spaces, dots or dashes")
	}
	if len(raw.Branches) == 0 || len(raw.Branches) > 16 {
		return Recipe{}, errors.New("a recipe has 1 to 16 branches")
	}
	r := Recipe{Version: 1, Name: raw.Name}
	seen, files := map[string]bool{}, map[string]string{} // files: each recording's name and format, and its branch
	for _, rb := range raw.Branches {
		if !nameRe.MatchString(rb.Name) || seen[rb.Name] {
			return Recipe{}, fmt.Errorf("branch %q: each branch needs a name of its own (1 to 40 letters)", rb.Name)
		}
		seen[rb.Name] = true
		b := Branch{Name: rb.Name}
		if len(rb.Blocks) == 0 || len(rb.Blocks) > 16 {
			return Recipe{}, fmt.Errorf("branch %s: a branch has 1 to 16 blocks", rb.Name)
		}
		for i, msg := range rb.Blocks {
			bl, err := parseBlock(msg, from, m)
			if err != nil {
				return Recipe{}, fmt.Errorf("branch %s, block %d: %v", rb.Name, i+1, err)
			}
			if bl.Type == "record" { // one file for two recordings: the second would write over the first
				file := bl.Name + "." + or(bl.Format, "mkv")
				if other, ok := files[file]; ok {
					return Recipe{}, fmt.Errorf("branch %s, block %d: branch %s already records %s as %s: give each recording a name of its own", rb.Name, i+1, other, bl.Name, or(bl.Format, "mkv"))
				}
				files[file] = rb.Name
			}
			b.Blocks = append(b.Blocks, bl)
		}
		if err := checkOrder(b); err != nil {
			return Recipe{}, fmt.Errorf("branch %s: %v", rb.Name, err)
		}
		r.Branches = append(r.Branches, b)
	}
	return r, nil
}

func strict(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.More() {
		return errors.New("more after the end")
	}
	return nil
}

func parseBlock(msg json.RawMessage, from From, m Machine) (Block, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(msg, &keys); err != nil {
		return Block{}, errors.New("a block is an object with a type")
	}
	var b Block
	_ = json.Unmarshal(keys["type"], &b.Type)
	if why, ok := later[b.Type]; ok {
		return Block{}, errors.New(why)
	}
	allowed, ok := blockFields[b.Type]
	if !ok {
		return Block{}, fmt.Errorf("there is no block %q", b.Type)
	}
	for k := range keys {
		if k != "type" && !slices.Contains(allowed, k) {
			return Block{}, fmt.Errorf("a %s block has no setting %q", b.Type, k)
		}
	}
	for _, k := range allowed { // a field given is a value: only leaving it out means its default
		v, given := keys[k]
		if !given {
			continue
		}
		what := zeroOf(v)
		if zeroIsValue[k] && what != "null" || !zeroIsDefault[k] {
			continue // a zero in range, or a field with no default: checkBlock says what it needs
		}
		if what != "" {
			return Block{}, fmt.Errorf("a %s block's %q is %s: leave it out for its default", b.Type, k, what)
		}
	}
	if err := strict(msg, &b); err != nil {
		return Block{}, fmt.Errorf("a %s block's settings are of the wrong kind", b.Type)
	}
	if b.Type == "own" {
		switch {
		case from == FromWeb:
			return Block{}, errors.New("an own command is written only in Link's panel or its config file on this machine, never sent from the web")
		case from == FromShared:
			return Block{}, errors.New("a shared recipe holds blocks only, never an own command")
		case m.Official:
			return Block{}, errors.New("this is one of OpenVibe's machines: it runs no own command")
		case m.Lent:
			return Block{}, errors.New("this machine is lent to other people: it runs no own command")
		}
	}
	return b, checkBlock(b)
}

// zeroIsDefault are the fields a block may leave out for a default. Given as 0, "", [] or null, one decodes to the
// same Block as a field left out, so it is refused before decoding, unless zeroIsValue: crop at 0 (left), sound
// gain_db 0 and track 0 are values in range, and only their null is refused.
var (
	zeroIsDefault = map[string]bool{"width": true, "height": true, "fps": true, "codec": true, "kbps": true, "at": true,
		"corner": true, "gain_db": true, "track": true, "format": true, "floor_gb": true, "places": true, "platforms": true}
	zeroIsValue = map[string]bool{"at": true, "gain_db": true, "track": true}
)

// zeroOf says which zero a field's raw value is ("null", "0", "empty"), or "" when it is none.
func zeroOf(v json.RawMessage) string {
	var x any
	if json.Unmarshal(v, &x) != nil {
		return "" // the wrong kind: strict says so
	}
	switch x := x.(type) {
	case nil:
		return "null"
	case float64:
		if x == 0 {
			return "0"
		}
	case string:
		if x == "" {
			return "empty"
		}
	case []any:
		if len(x) == 0 {
			return "empty"
		}
	}
	return ""
}

func checkBlock(b Block) error {
	bad := func(s string) error { return fmt.Errorf("a %s block needs %s", b.Type, s) }
	corner := b.Corner == "" || inSet(b.Corner, "top-left", "top-right", "bottom-left", "bottom-right")
	switch b.Type {
	case "video":
		if b.Width != 0 && (b.Width < 160 || b.Width > 7680 || b.Width%2 != 0) || b.Height != 0 && (b.Height < 90 || b.Height > 4320 || b.Height%2 != 0) {
			return bad("an even width of 160 to 7680 and height of 90 to 4320")
		}
		if b.FPS < 0 || b.FPS > 120 || b.Kbps != 0 && (b.Kbps < 100 || b.Kbps > 100000) {
			return bad("fps from 1 to 120 and kbps from 100 to 100000")
		}
		if b.Codec != "" && !inSet(b.Codec, "h264", "hevc", "av1") {
			return bad("codec h264, hevc or av1")
		}
	case "crop":
		if !inSet(b.Shape, "upright", "square") || b.At != nil && (*b.At < 0 || *b.At > 1) {
			return bad(`shape "upright" or "square" and "at" from 0 (left) to 1 (right)`)
		}
	case "picture":
		if !pictureRe.MatchString(b.Picture) || !corner {
			return bad("a .png or .jpg file name in Link's recordings folder (no folders) and a corner")
		}
	case "text":
		if !wordsRe.MatchString(b.Text) || !corner {
			return bad("1 to 80 letters, digits, spaces or . ! ? # @ ( ) & + - and a corner")
		}
	case "sound":
		if !(b.GainDB >= -30 && b.GainDB <= 20) || b.Track < 0 || b.Track > 7 {
			return bad("gain_db from -30 to 20 and track from 0 to 7")
		}
	case "delay":
		if b.Seconds < 1 || b.Seconds > 600 {
			return bad("seconds from 1 to 600")
		}
	case "record":
		if b.Format == "srt" {
			return errors.New("SRT is a way to send to a place, not a file: send to an SRT place instead")
		}
		if !fileRe.MatchString(b.Name) || b.Format != "" && !inSet(b.Format, "mkv", "mp4", "ts", "flv", "hls") {
			return bad("a name of 1 to 40 letters, digits or dashes and format mkv, mp4, ts, flv or hls")
		}
		if b.FloorGB != 0 && !(b.FloorGB >= 0.5 && b.FloorGB <= 10000) {
			return bad("floor_gb from 0.5 to 10000")
		}
	case "send":
		if n := len(b.Places) + len(b.Platforms); n == 0 || n > 64 {
			return bad("1 to 64 places or platforms")
		}
		for _, p := range b.Places {
			if p != "*" && !nameRe.MatchString(p) {
				return bad(`places by their names, or "*" for every place no other branch names`)
			}
		}
		for _, p := range b.Platforms {
			if !platformRe.MatchString(p) {
				return bad("platforms by their names, such as twitch or tiktok")
			}
		}
	case "own":
		if b.Filter == "" || len(b.Filter) > 2000 || strings.ContainsAny(b.Filter, ";[]\n") {
			return bad("one chain of ffmpeg video filters, without ; [ ] or new lines")
		}
	}
	return nil
}

// checkOrder: the picture and sound blocks first, each type once, then what goes out (record, send), at least one.
func checkOrder(b Branch) error {
	seen, out := map[string]bool{}, false
	for _, bl := range b.Blocks {
		isOut := bl.Type == "record" || bl.Type == "send"
		switch {
		case seen[bl.Type] && !isOut:
			return fmt.Errorf("a branch has one %s block", bl.Type)
		case out && !isOut:
			return fmt.Errorf("the %s block comes before record and send", bl.Type)
		}
		seen[bl.Type], out = true, out || isOut
		if seen["pass"] && (seen["video"] || seen["crop"] || seen["picture"] || seen["text"] || seen["own"]) {
			return errors.New("pass keeps the picture as it is: leave it out when a block changes the picture")
		}
	}
	if !out {
		return errors.New("a branch ends with record or send")
	}
	return nil
}

//go:embed recipes/*.json
var readyFS embed.FS

// Ready are the ready recipes, in the order the person sees them.
func Ready() []Recipe {
	var out []Recipe
	for _, f := range []string{"everywhere", "wide-and-upright", "keep-a-copy", "low-data"} {
		data, _ := readyFS.ReadFile("recipes/" + f + ".json")
		r, err := Parse(data, FromShared, Machine{})
		if err != nil {
			panic("ready recipe " + f + ": " + err.Error())
		}
		out = append(out, r)
	}
	return out
}
