package service

import (
	"errors"
	"strings"
	"unicode"
)

// Values from API requests that end up on a node are checked before they get there.
//
// The init script quotes every value for the shell (see shellQuote), so none of them can run a command
// there. That is not the end of their journey: vke-agent uses them again on the node. It passes the
// Kubernetes version to the RKE2 installer, which older agent releases do by building a shell command
// line, and it writes node labels and taints into RKE2's config file, one per line. A value that is a
// harmless shell word can still be a second command, or a second config line, at that point. VKE cannot
// change agents that are already released, so it does not hand them such values.

// ErrInvalidKubernetesVersion means the Kubernetes version is not shaped like a version.
var ErrInvalidKubernetesVersion = errors.New("kubernetes version is not a valid version string")

// ErrInvalidNodeValue means a node label or taint contains a control character or line break.
var ErrInvalidNodeValue = errors.New("node labels and taints must not contain control characters or line breaks")

const maxKubernetesVersionLen = 64

// safeKubernetesVersion reports whether v can be handed to a node as the Kubernetes version. It does
// not know which versions exist; the RKE2 installer decides that. It rules out everything a shell or a
// config file would read as more than one word: spaces, quotes, ';', '|', '&', '$', backticks, line
// breaks. An empty version is allowed: the installer then picks its default, as it always has.
func safeKubernetesVersion(v string) bool {
	if len(v) > maxKubernetesVersionLen {
		return false
	}
	for i, r := range v {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case i > 0 && strings.ContainsRune(".+-_", r):
		default:
			return false
		}
	}
	return true
}

// hasLineBreakOrControl reports whether s holds a character that ends a line in a YAML file or is not
// printable. U+2028 and U+2029 are line breaks to a YAML parser although Unicode does not class them
// as control characters.
func hasLineBreakOrControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return true
		}
	}
	return false
}

// safeNodeValues reports whether node labels or taints can be handed to a node.
func safeNodeValues(values ...string) bool {
	for _, v := range values {
		if hasLineBreakOrControl(v) {
			return false
		}
	}
	return true
}
