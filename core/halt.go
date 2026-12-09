package core

import (
	"context"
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

// HaltError wraps ErrHalted with the active HaltState, optional underlying Cause, and blocked effect key.
type HaltError struct {
	EffectKey string
	State     HaltState
	Cause     error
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

func (e *HaltError) Unwrap() []error {
	if e.Cause != nil {
		return []error{ErrHalted, e.Cause}
	}
	return []error{ErrHalted}
}

// CheckHalt fails closed when the surface cannot read its kill switch.
func CheckHalt(ctx context.Context, read func(context.Context) (HaltState, error), effectKey string) error {
	if read == nil {
		return nil
	}
	halt, err := read(ctx)
	if err != nil {
		return &HaltError{EffectKey: effectKey, State: HaltState{Halted: true, Reason: "halt check failed: " + err.Error()}, Cause: err}
	}
	if halt.Halted {
		return &HaltError{EffectKey: effectKey, State: halt}
	}
	return nil
}
