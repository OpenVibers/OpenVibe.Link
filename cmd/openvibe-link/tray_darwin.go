//go:build darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

// On macOS the tray library needs cgo and the release builds without it, so `openvibe-link tray` has no menu there: it
// asks with a dialog for each machine's access request (tray_dialog.go) while it runs, and the computer plugin asks
// with its own dialog for its requests.

// noMenu is the tray's UI on macOS: there is no menu to draw.
type noMenu struct{}

func (noMenu) SetIcon(string)      {}
func (noMenu) SetTooltip(string)   {}
func (noMenu) SetHeader(string)    {}
func (noMenu) SetLevel(string)     {}
func (noMenu) SetStopped(bool)     {}
func (noMenu) SetSlots([]traySlot) {}
func (noMenu) SetPanel(bool)       {}

func runTray(g *globals) error {
	if _, err := exec.LookPath("osascript"); err != nil {
		return errors.New("the tray's dialogs need osascript, which this Mac does not have")
	}
	run := func(ctx context.Context, script string) (string, bool) {
		return runPrompt(ctx, "osascript", "-e", script)
	}
	open := func(u string) { _ = runDetached("open", u) }
	dialogs := newDialogNotifier(run, open)
	core := newTrayCore(g.paths.SocketPath(), noMenu{}, dialogs)
	core.claim = false
	stopSig := make(chan os.Signal, 1)
	signal.Notify(stopSig, os.Interrupt, syscall.SIGTERM)
	fmt.Println("Asking with a dialog for each machine's access request; Ctrl-C ends it.")
	t := time.NewTicker(trayPoll)
	defer t.Stop()
	core.tick()
	for {
		select {
		case <-t.C:
			core.tick()
		case a := <-dialogs.Answers():
			if err := core.answerByID(a.ID, a.Approved); err != nil {
				g.log.Info("tray answer", "id", a.ID, "err", err)
			}
			core.tick()
		case <-stopSig:
			core.quit()
			return nil
		}
	}
}

func trayAutostart(bool, string, string, io.Writer) error {
	return errors.New("--autostart is for Linux and Windows; on macOS start `openvibe-link tray` yourself")
}
