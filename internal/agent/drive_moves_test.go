package agent

import (
	"encoding/json"
	"testing"
)

// The microphone's denoiser follows the wheels (video/mic_motors.go): a drive that turns them, not one that stops them.
func TestDriveMovesIsAnyNumberAwayFromZero(t *testing.T) {
	cases := map[string]bool{
		`{"x": 0.5, "y": 0, "rotation": 0}`:  true,
		`{"x": 0, "y": 0, "rotation": -0.3}`: true,
		`{"speed": 0.1}`:                     true,
		`{"x": 0, "y": 0, "rotation": 0}`:    false,
		`{"x": 0.01, "y": -0.01}`:            false,
		`{}`:                                 false,
		`null`:                               false,
	}
	for in, want := range cases {
		if got := driveMoves(json.RawMessage(in)); got != want {
			t.Fatalf("%s → %v, want %v", in, got, want)
		}
	}
}
