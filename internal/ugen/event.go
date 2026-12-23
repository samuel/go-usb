package ugen

import "strings"

// parseEvent parses a USB notification, a line of the form
//
//	!system=USB subsystem=DEVICE type=ATTACH ugen=ugen0.2 sernum="a \"b\"" ...
//
// into its variables. It reports false for any other event.
func parseEvent(s string) (map[string]string, bool) {
	s, ok := strings.CutPrefix(s, "!")
	if !ok {
		return nil, false
	}
	vars := map[string]string{}
	for {
		s = strings.TrimLeft(s, " \n\x00")
		key, rest, ok := strings.Cut(s, "=")
		if !ok {
			break
		}
		var value string
		if quoted, ok := strings.CutPrefix(rest, `"`); ok {
			value, s = unquote(quoted)
		} else {
			end := strings.IndexAny(rest, " \n\x00")
			if end < 0 {
				end = len(rest)
			}
			value, s = rest[:end], rest[end:]
		}
		vars[key] = value
	}
	return vars, vars["system"] == "USB"
}

// unquote reads a string up to its closing quote, undoing the backslash escapes
// of the kernel's devctl_safe_quote_sb, and returns it with what follows.
func unquote(s string) (value, rest string) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '"':
			return b.String(), s[i+1:]
		case s[i] == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String(), ""
}
