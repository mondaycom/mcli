// Package auth implements Monday OAuth login and noninteractive token renewal.
package auth

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/mondaycom/mcli/internal/config"
	"github.com/mondaycom/mcli/internal/errs"
)

// Lock serializes credential changes across CLI and daemon processes. Locks are
// released by the OS even when a process is killed. Keychain storage is global.
func Lock(ctx context.Context, backend config.SecretBackend, dir string) (func(), error) {
	lockDir := filepath.Join(dir, "locks")
	if backend == config.BackendKeychain {
		// Keychain credentials are global across config directories.
		cache, err := os.UserCacheDir()
		if err != nil {
			return nil, errs.Auth("locate credential lock directory")
		}
		lockDir = filepath.Join(cache, "mcli")
	}
	if err := os.MkdirAll(lockDir, 0700); err != nil {
		return nil, errs.Auth("create credential lock directory")
	}
	f, err := os.OpenFile(filepath.Join(lockDir, "credentials.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, errs.Auth("open credential lock")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN {
			_ = f.Close()
			return nil, errs.Auth("lock credentials")
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, errs.Interrupted("waiting for credential lock cancelled or timed out")
		case <-time.After(25 * time.Millisecond):
		}
	}
}
