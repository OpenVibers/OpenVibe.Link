//go:build windows

package send

// SystemClipboard's change count is the clipboard sequence number. In that command [char]34 is a double quote: the C#
// literal needs one, and the command line then carries none.
func SystemClipboard() Clipboard {
	return &commandClipboard{
		read:  [][]string{{"powershell", "-NoProfile", "-NonInteractive", "-Command", "[Console]::Out.Write((Get-Clipboard -Raw))"}},
		write: [][]string{{"powershell", "-NoProfile", "-NonInteractive", "-Command", "[Console]::In.ReadToEnd() | Set-Clipboard"}},
		count: []string{"powershell", "-NoProfile", "-NonInteractive", "-Command", "$q=[char]34; Add-Type -Namespace OpenVibeLink -Name Clip -MemberDefinition ('[DllImport(' + $q + 'user32.dll' + $q + ')] public static extern uint GetClipboardSequenceNumber();'); [OpenVibeLink.Clip]::GetClipboardSequenceNumber()"},
		tool:  "PowerShell's clipboard",
	}
}
