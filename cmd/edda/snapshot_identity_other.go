//go:build !linux && !darwin && !windows

package main

import "errors"

func snapshotWorkingDirectoryIdentity() (device, fileID uint64, err error) {
	return 0, 0, errors.New("guarded snapshot installation is not supported on this platform")
}
