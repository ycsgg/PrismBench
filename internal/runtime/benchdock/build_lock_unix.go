//go:build !windows

package benchdock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// acquireBuildFileLock acquires an exclusive cross-process flock on
// <os.TempDir()>/prism-build-locks/build-<sha256(tag)[:12]>.lock while respecting ctx cancellation.
func acquireBuildFileLock(ctx context.Context, tag string) (func(), error) {
	lockDir := filepath.Join(os.TempDir(), "prism-build-locks")
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(tag))
	lockPath := filepath.Join(lockDir, fmt.Sprintf("build-%s.lock", hex.EncodeToString(sum[:6])))
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}

	fd := int(f.Fd())
	for {
		err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN && err != syscall.EINTR {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}

	return func() {
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
