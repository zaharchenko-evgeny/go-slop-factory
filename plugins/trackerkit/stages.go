package trackerkit

import (
	"strings"
	"sync"
)

// StageSet matches "<prefix><stage>" tags/labels against the workflow's declared stages when
// Set has been called, or any non-lesson "<prefix>*" label when unset (standalone tracker use).
type StageSet struct {
	mu     sync.RWMutex
	stages map[string]bool
}

// Set records the workflow's declared stage names.
func (s *StageSet) Set(stages []string) {
	m := make(map[string]bool, len(stages))
	for _, st := range stages {
		if st != "" {
			m[st] = true
		}
	}
	s.mu.Lock()
	s.stages = m
	s.mu.Unlock()
}

// Parse reports whether label is a stage label under prefix and returns the stage name.
func (s *StageSet) Parse(prefix, label string) (string, bool) {
	if label == LessonLabel || !strings.HasPrefix(label, prefix) {
		return "", false
	}
	st := strings.TrimPrefix(label, prefix)
	s.mu.RLock()
	known := s.stages
	s.mu.RUnlock()
	if len(known) > 0 && !known[st] {
		return "", false
	}
	return st, true
}

// Of returns the first stage name found among labels under prefix, or "".
func (s *StageSet) Of(prefix string, labels []string) string {
	for _, l := range labels {
		if st, ok := s.Parse(prefix, l); ok {
			return st
		}
	}
	return ""
}
