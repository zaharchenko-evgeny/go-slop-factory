package pod

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const maxNameLen = 63

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:8]
}

// dnsName turns s into a DNS-1123 label of at most 63 characters. A lossy sanitize or a cut
// appends a hash of the original, so two different inputs never share a name.
func dnsName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	clean := strings.Trim(b.String(), "-")
	if clean == s && len(clean) <= maxNameLen && clean != "" {
		return clean
	}
	if clean == "" {
		clean = "x"
	}
	if len(clean) > maxNameLen-9 {
		clean = strings.TrimRight(clean[:maxNameLen-9], "-")
	}
	return clean + "-" + shortHash(s)
}

// podName is factory-<executor>-<id>; the hash covers the whole composed name when it is long.
func podName(executor, id string) string {
	return dnsName("factory-" + executor + "-" + id)
}

func taskPodName(executor, taskKey string) string {
	return dnsName("factory-" + executor + "-task-" + taskKey)
}

func isLabelValue(s string) bool {
	if len(s) > maxNameLen {
		return false
	}
	for i, r := range s {
		alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		edge := i == 0 || i == len(s)-1
		if !alnum && (edge || (r != '-' && r != '_' && r != '.')) {
			return false
		}
	}
	return true
}

// labelValue keeps s when it is a valid label value, else a hashed DNS form. The exact value
// is kept in an annotation.
func labelValue(s string) string {
	if isLabelValue(s) {
		return s
	}
	return dnsName(s)
}
