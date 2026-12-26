//go:build darwin

package send

func SystemClipboard() Clipboard {
	return &commandClipboard{
		read:  [][]string{{"pbpaste"}},
		write: [][]string{{"pbcopy"}},
		count: []string{"osascript", "-l", "JavaScript", "-e", "ObjC.import('AppKit'); $.NSPasteboard.generalPasteboard.changeCount"},
		tool:  "pbpaste and pbcopy",
	}
}
