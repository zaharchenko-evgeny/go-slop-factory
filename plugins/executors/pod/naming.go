package pod

import (
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
)

// podName is factory-<executor>-<id>; the hash covers the whole composed name when it is long.
func podName(executor, id string) string {
	return kubekit.DNSName("factory-" + executor + "-" + id)
}

func taskPodName(executor, taskKey string) string {
	return kubekit.DNSName("factory-" + executor + "-task-" + taskKey)
}

func isLabelValue(s string) bool {
	if len(s) > kubekit.MaxNameLen {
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
	return kubekit.DNSName(s)
}

func isAlreadyExists(err error) bool {
	return err != nil && strings.Contains(err.Error(), "AlreadyExists")
}
