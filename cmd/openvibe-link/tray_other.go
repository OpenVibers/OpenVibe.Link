//go:build !linux && !windows && !darwin

package main

import (
	"errors"
	"io"
)

// The tray is for Linux and Windows (a menu) and macOS (a dialog for each machine's request); elsewhere the requests
// wait for `openvibe-link approvals`.
var errTrayPlatform = errors.New("the tray is for Linux, Windows and macOS; here answer with openvibe-link approvals")

func runTray(*globals) error                              { return errTrayPlatform }
func trayAutostart(bool, string, string, io.Writer) error { return errTrayPlatform }
