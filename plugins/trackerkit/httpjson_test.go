package trackerkit

import (
	"errors"
	"fmt"
	"net"
	"testing"
)

// A delivery that fails with a net.Error stays pending and uses no attempt.
func TestOnlyAnUnavailableServiceCountsAsANetworkFailure(t *testing.T) {
	for status, want := range map[int]bool{429: true, 502: true, 503: true, 504: true, 400: false, 401: false, 404: false, 422: false, 500: false} {
		var netErr net.Error
		if got := errors.As(fmt.Errorf("apply: %w", &HTTPError{Status: status}), &netErr); got != want {
			t.Errorf("HTTP %d: network failure = %v, want %v", status, got, want)
		}
	}
}
