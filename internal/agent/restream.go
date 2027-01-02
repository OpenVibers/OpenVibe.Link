package agent

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/panel"
	"github.com/OpenVibers/OpenVibe.Link/internal/restream"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
)

// panelRestream is the panel's "Restream" section, from this machine's own files.
func (n *Agent) panelRestream() *panel.Restream {
	return restreamPanel(n.opt.Paths.StateDir, restream.FindFFmpeg(), time.Now())
}

// restreamPanel reads the switch and the last upload test (restream.json) and what a running restream last wrote
// (restream-now.json). The warning counts the places still meant to send: not the failed, refused or stopped ones.
func restreamPanel(dir string, ff restream.FFmpeg, now time.Time) *panel.Restream {
	set := restream.LoadSettings(dir)
	out := &panel.Restream{FFmpeg: ff.Path, Install: ff.Install, AllowPrivate: set.AllowPrivate, Send: set.Send, QualityKbps: restream.DefaultQualityKbps}
	on := 0
	snap, sending := restream.ReadSnapshot(dir, now)
	if w, ok := restream.ReadWait(dir); set.Send && !sending && ok {
		out.Now = w.Say(now)
	} else if set.Send && !sending {
		out.Now = restream.Wait{}.Say(now)
	}
	if sending {
		out.Source, out.Keys, out.Places, out.UploadInUseKbps = snap.Source, snap.Keys, snap.Places, snap.UploadKbps
		if snap.QualityKbps > 0 {
			out.QualityKbps = snap.QualityKbps
		}
		for _, p := range snap.Places {
			if p.State != "failed" && p.State != "refused" && p.State != "stopped" {
				on++
			}
		}
	}
	if u := set.Upload; u != nil {
		out.UploadKbps, out.TestedAt = u.Kbps, u.At
		out.Fits = restream.Fits(u.Kbps, out.QualityKbps)
		out.Warning = restream.Warning(on, *u, out.QualityKbps)
	}
	return out
}

// restreamUploadTest is the panel's "Test my upload" button. Nothing else calls it.
func (n *Agent) restreamUploadTest(ctx context.Context) (restream.Upload, error) {
	return n.watchedUploadTest(ctx, restream.DefaultUploadTest, nil)
}

// errPausedDuringTest: a stop latched while the test ran. Like a file send, the test ends at once (onLatch) and keeps
// nothing.
var errPausedDuringTest = errors.New("Link was paused: the upload test stopped and nothing was kept")

func (n *Agent) watchedUploadTest(ctx context.Context, url string, client *http.Client) (restream.Upload, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	n.mu.Lock()
	if n.restreamTests == nil {
		n.restreamTests = map[*context.CancelCauseFunc]bool{}
	}
	n.restreamTests[&cancel] = true
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		delete(n.restreamTests, &cancel)
		n.mu.Unlock()
	}()
	// Checked after the test is watched: a stop latched in between is seen here or ends it through onLatch.
	if n.latch.State().Stopped() {
		return restream.Upload{}, errors.New("Link is paused: resume it first")
	}
	u, err := uploadTest(ctx, n.opt.Paths.StateDir, url, client, func() bool { return n.latch.State().Stopped() })
	// The one that took restream.json's lock first is said: a result kept before the stop is kept and said so, and a
	// stop before it (the test ended, or the result refused under the lock) says nothing was kept.
	if err != nil && (errors.Is(err, errPausedDuringTest) || errors.Is(context.Cause(ctx), errPausedDuringTest)) {
		return restream.Upload{}, errPausedDuringTest
	}
	return u, err
}

// endRestreamTests ends every upload test in flight when st is a stop (the latch's own callback).
func (n *Agent) endRestreamTests(st safety.LatchState) {
	if !st.Stopped() {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for c := range n.restreamTests {
		(*c)(errPausedDuringTest)
	}
}

// uploadTest runs one test and keeps its result. The test's lock file is the machine's: the panel's test and
// `openvibe-link restream test` never run beside each other. paused (nil for none) is the stop latch, read again under
// restream.json's lock.
func uploadTest(ctx context.Context, dir, url string, client *http.Client, paused func() bool) (restream.Upload, error) {
	unlock, ok, err := restream.TryLock(filepath.Join(dir, restream.UploadTestLock))
	if err != nil {
		return restream.Upload{}, err
	}
	if !ok {
		return restream.Upload{}, errors.New("an upload test is already running")
	}
	defer unlock()
	if restream.Busy(dir, time.Now()) {
		return restream.Upload{}, errors.New("stop sending first: the test would take the upload your places use")
	}
	u, err := restream.MeasureUpload(ctx, client, url, restream.UploadTestFor)
	if err != nil {
		return restream.Upload{}, err
	}
	// Ended while its answer came or while it waited for restream.json's lock (a stop, the window gone): checked under
	// that lock, so a stop before the write keeps nothing.
	if err := restream.ChangeSettingsIf(dir, func(s *restream.Settings) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if paused != nil && paused() {
			return errPausedDuringTest
		}
		s.Upload = &u
		return nil
	}); err != nil {
		return restream.Upload{}, err
	}
	return u, nil
}

// setRestreamAllowPrivate is the panel's "Allow places inside my network" switch. Only this window sets it.
func (n *Agent) setRestreamAllowPrivate(on bool) error {
	if err := changeRestream(n.opt.Paths.StateDir, func(s *restream.Settings) { s.AllowPrivate = on }); err != nil {
		return err
	}
	if on {
		n.addActivity("Restream: places inside your network allowed")
	} else {
		n.addActivity("Restream: places inside your network refused")
	}
	return nil
}

// setRestreamSend is the panel's "Send my streams from this machine" switch: this Link's service sends while it is
// on, and hands every place back when it goes off. Only this window (or `openvibe-link restream on|off`) sets it.
func (n *Agent) setRestreamSend(on bool) error {
	if err := changeRestream(n.opt.Paths.StateDir, func(s *restream.Settings) { s.Send = on }); err != nil {
		return err
	}
	if on {
		n.addActivity("Restream: sending from this machine turned on")
	} else {
		n.addActivity("Restream: sending from this machine turned off")
	}
	return nil
}

// changeRestream is the panel's change of restream.json: under the lock `openvibe-link restream on|off` holds too, so
// neither loses the other's change.
func changeRestream(dir string, f func(*restream.Settings)) error {
	return restream.ChangeSettings(dir, f)
}
