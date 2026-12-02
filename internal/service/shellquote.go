package service

import "strings"

// shellQuote makes s safe to write into the node init script as one shell word, or as part of one.
//
// The script runs as root on every new node, and several of its values come from API requests: the
// cluster name, the Kubernetes version, node group labels and taints. Without quoting, a value such as
// "x; curl ... | sh" would run as a command on the node.
//
// A value made only of characters the shell does not interpret is returned unchanged, so for ordinary
// names, versions, UUIDs and URLs the rendered script is byte for byte what it was before. Anything
// else is wrapped in single quotes, inside which the shell interprets nothing. The empty string stays
// empty: the template writes "--flag=" for a value that is not set.
func shellQuote(s string) string {
	// A NUL byte cannot be part of a shell word, and bash refuses a script that contains one.
	s = strings.ReplaceAll(s, "\x00", "")
	if s == "" || isShellSafe(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isShellSafe(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("@%+=:,./_-", r):
		default:
			return false
		}
	}
	return true
}

// shellQuoteValues applies shellQuote to every value, so a key added to the template data later is
// quoted without anyone having to remember it.
func shellQuoteValues(values map[string]string) map[string]string {
	quoted := make(map[string]string, len(values))
	for key, value := range values {
		quoted[key] = shellQuote(value)
	}
	return quoted
}
