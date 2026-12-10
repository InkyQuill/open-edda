//go:build unix

package fileproject

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func lockSyncStateFile(root string) (func(), error) {
	eddaDir := filepath.Join(root, ".edda")
	if err := os.MkdirAll(eddaDir, 0o755); err != nil {
		return nil, fmt.Errorf("create .edda directory: %w", err)
	}
	file, err := os.OpenFile(filepath.Join(eddaDir, "state.local.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open sync state lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock sync state: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}
