package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// unknownFields answers why a command carries a field its kind does not read (plan item 13), or "" when it carries
// none. The core rebuilds screen_stream and desk.stream before the computer plugin sees them, so a field it does not
// read would otherwise be dropped here and the command run with its default (a "secconds" streamed for ten minutes,
// an "allow_site" streamed with the machine's own allow list). The answer is the computer plugin's: the kind, at most
// three of the names (escaped, 40 characters each) and the names it takes; only names are checked, never values, so
// nothing a caller sent is repeated. Names match exactly: a "Seconds" is refused, not read as seconds.
func unknownFields(kind string, raw json.RawMessage, known ...string) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	take := map[string]bool{}
	for _, k := range known {
		take[k] = true
	}
	var unknown []string
	for k := range obj {
		if !take[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) == 0 {
		return ""
	}
	sort.Strings(unknown)
	named := make([]string, 0, 3)
	for _, k := range unknown[:min(3, len(unknown))] {
		named = append(named, plainName(k, 40))
	}
	more := ""
	if len(unknown) > 3 {
		more = " …"
	}
	sorted := append([]string(nil), known...)
	sort.Strings(sorted)
	return fmt.Sprintf("%s does not take %s%s: it takes %s", kind, strings.Join(named, ", "), more, strings.Join(sorted, ", "))
}

// hasField says whether a command's value names the field (exactly, as unknownFields matches names).
func hasField(raw json.RawMessage, name string) bool {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	_, ok := obj[name]
	return ok
}

// plainName is a field name safe to show on one line, at most max characters: control, format (bidi included) and
// line-separator characters are escaped as the computer plugin escapes them.
func plainName(s string, max int) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		var part string
		switch {
		case r == '\n':
			part = `\n`
		case r == '\r':
			part = `\r`
		case r == '\t':
			part = `\t`
		case unicode.IsGraphic(r) && r != '\u2028' && r != '\u2029':
			part = string(r)
		case r <= 0xff:
			part = fmt.Sprintf(`\x%02x`, r)
		default:
			part = fmt.Sprintf(`\u%04x`, r)
		}
		for _, c := range part {
			if n == max {
				return b.String()
			}
			b.WriteRune(c)
			n++
		}
	}
	return b.String()
}
