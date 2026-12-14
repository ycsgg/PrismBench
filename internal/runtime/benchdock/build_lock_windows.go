//go:build windows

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
	"unsafe"
)

var (
	benchKernel32    = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = benchKernel32.NewProc("LockFileEx")
	procUnlockFileEx = benchKernel32.NewProc("UnlockFileEx")
)

const (
	winLockfileExclusiveLock   = 0x00000002
	winLockfileFailImmediately = 0x00000001
	winErrLockViolation        = syscall.Errno(33)
)

// acquireBuildFileLock acquires an exclusive cross-process Windows file lock on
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

	var ov syscall.Overlapped
	handle := f.Fd()
	for {
		r1, _, callErr := procLockFileEx.Call(
			handle,
			winLockfileExclusiveLock|winLockfileFailImmediately,
			0,
			1,
			0,
			uintptr(unsafe.Pointer(&ov)),
		)
		if r1 != 0 {
			break
		}
		if callErr != winErrLockViolation && callErr != syscall.ERROR_IO_PENDING {
			_ = f.Close()
			return nil, callErr
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}

	return func() {
		var unlockOv syscall.Overlapped
		_, _, _ = procUnlockFileEx.Call(handle, 0, 1, 0, uintptr(unsafe.Pointer(&unlockOv)))
		_ = f.Close()
	}, nil
}
