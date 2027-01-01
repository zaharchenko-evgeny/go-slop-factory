package trackerkit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// lock excludes every other writer of the store, in this process and in others.
func (b *Base) lock(ctx context.Context) (func(), error) {
	b.mu.Lock()
	err := b.store.Init(ctx)
	if err == nil {
		var unlock func()
		if unlock, err = b.store.Lock(ctx); err == nil {
			return func() { unlock(); b.mu.Unlock() }, nil
		}
	}
	b.mu.Unlock()
	return nil, err
}

// LockDir takes an exclusive flock on dir itself, so it leaves no lock file, and returns its release.
// It excludes other processes and other opens in this one.
func LockDir(ctx context.Context, dir string) (func(), error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("lock tracker: %w", err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, nil // closing the description drops its lock
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("lock tracker %s: %w", dir, err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("lock tracker %s: %w", dir, ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
}
