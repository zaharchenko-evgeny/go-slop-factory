package cli

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
)

// isStopKey reports whether a raw read chunk represents bare Esc or Ctrl-C (ignoring multi-byte
// ANSI escape sequences such as arrow keys).
func isStopKey(buf []byte) bool {
	if len(buf) == 0 {
		return false
	}
	if len(buf) == 1 && buf[0] == 0x1b {
		return true
	}
	for _, b := range buf {
		if b == 0x03 {
			return true
		}
	}
	return false
}

// watchForegroundStop listens on an interactive TTY for bare Esc (or EOF when the terminal closes)
// and cancels ctx. It returns a restore function that must be deferred to reset terminal settings.
func watchForegroundStop(ctx context.Context, cancel context.CancelFunc, stdin io.Reader) func() {
	f, ok := stdin.(*os.File)
	if !ok {
		return func() {}
	}
	info, err := f.Stat()
	if err != nil || (info.Mode()&os.ModeCharDevice) == 0 {
		return func() {}
	}
	saved, err := sttyRun(f, "-g")
	if err != nil {
		return func() {}
	}
	if _, err := sttyRun(f, "-icanon", "-echo", "min", "1", "time", "0"); err != nil {
		return func() {}
	}
	go func() {
		buf := make([]byte, 8)
		for {
			n, rerr := f.Read(buf)
			if n > 0 && isStopKey(buf[:n]) {
				cancel()
				return
			}
			if rerr != nil || ctx.Err() != nil {
				return
			}
		}
	}()
	return func() {
		_, _ = sttyRun(f, strings.TrimSpace(saved))
	}
}

func sttyRun(tty *os.File, args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = tty
	out, err := cmd.Output()
	return string(out), err
}
