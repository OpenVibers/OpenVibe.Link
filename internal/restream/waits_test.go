package restream

import (
	"testing"
	"time"
)

// Each wait is said with the one thing to do, and a wait the service no longer writes is gone.
func TestAWaitSaysWhatToDo(t *testing.T) {
	dir := t.TempDir()
	if _, ok := ReadWait(dir); ok {
		t.Fatal("nothing written yet")
	}
	now := time.Now()
	if err := WriteWait(dir, Wait{For: WaitFFmpeg, Do: "sudo apt install ffmpeg", At: now}); err != nil {
		t.Fatal(err)
	}
	w, ok := ReadWait(dir)
	if got := w.Say(now); !ok || got != "On. It waits for ffmpeg: sudo apt install ffmpeg. Link tries again every minute." {
		t.Fatalf("ffmpeg: %v %q", ok, got)
	}
	for _, c := range []struct {
		w    Wait
		want string
	}{
		{Wait{For: WaitFFmpeg}, "On. It waits for ffmpeg: get it from https://ffmpeg.org/download.html. Link tries again every minute."},
		{Wait{For: WaitRestart, Do: "OpenRestream refused this machine (HTTP 500)", Again: now.Add(20 * time.Second)},
			"On. The last try ended (OpenRestream refused this machine (HTTP 500)). Link starts it again in 20s."},
		{Wait{For: WaitRestart, Again: now.Add(-time.Second)}, "On. The last try ended. Link starts it again now."},
		{Wait{For: WaitStarting}, "On. It is starting."},
		{Wait{}, "On. It is starting."},
	} {
		if got := c.w.Say(now); got != c.want {
			t.Errorf("%+v: %q, want %q", c.w, got, c.want)
		}
	}
	ClearWait(dir)
	if _, ok := ReadWait(dir); ok {
		t.Fatal("cleared, it still waits")
	}
}
