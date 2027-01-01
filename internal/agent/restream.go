package agent

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/panel"
	"github.com/OpenVibers/OpenVibe.Link/internal/restream"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
)

// One upload test at a time on this machine.
var restreamTesting sync.Mutex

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
	u, err := uploadTest(ctx, n.opt.Paths.StateDir, url, client)
	if errors.Is(context.Cause(ctx), errPausedDuringTest) {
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

func uploadTest(ctx context.Context, dir, url string, client *http.Client) (restream.Upload, error) {
	if !restreamTesting.TryLock() {
		return restream.Upload{}, errors.New("an upload test is already running")
	}
	defer restreamTesting.Unlock()
	if restream.Busy(dir, time.Now()) {
		return restream.Upload{}, errors.New("stop sending first: the test would take the upload your places use")
	}
	u, err := restream.MeasureUpload(ctx, client, url, restream.UploadTestFor)
	if err != nil {
		return restream.Upload{}, err
	}
	// Ended while its answer came (a stop, the window gone): the result is not kept.
	if err := ctx.Err(); err != nil {
		return restream.Upload{}, err
	}
	return u, changeRestream(dir, func(s *restream.Settings) { s.Upload = &u })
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
