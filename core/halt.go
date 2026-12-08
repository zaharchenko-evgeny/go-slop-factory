package core

import (
	"errors"
	"fmt"
	"time"
)

// ErrHalted is returned when the factory kill switch blocks an outbound mutation.
var ErrHalted = errors.New("factory halted")

// HaltState captures whether outbound mutations are frozen and why.
type HaltState struct {
	Halted bool      `json:"halted"`
	Reason string    `json:"reason,omitempty"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at,omitempty"`
}

// HaltError wraps ErrHalted with the active HaltState and blocked effect key.
type HaltError struct {
	EffectKey string
	State     HaltState
}

func (e *HaltError) Error() string {
	reason := e.State.Reason
	if reason == "" {
		reason = "kill switch active"
	}
	if e.EffectKey != "" {
		return fmt.Sprintf("factory halted before %s: %s", e.EffectKey, reason)
	}
	return fmt.Sprintf("factory halted: %s", reason)
}

func (e *HaltError) Unwrap() error { return ErrHalted }
