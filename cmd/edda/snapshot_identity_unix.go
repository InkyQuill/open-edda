//go:build linux || darwin

package main

import "syscall"

func snapshotWorkingDirectoryIdentity() (device, fileID uint64, err error) {
	var info syscall.Stat_t
	if err := syscall.Stat(".", &info); err != nil {
		return 0, 0, err
	}
	return uint64(info.Dev), uint64(info.Ino), nil
}
