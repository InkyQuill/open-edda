//go:build unix

package main

import (
	"golang.org/x/sys/unix"
	"os"
	"strings"
)

func openReviewSnapshot(root, name string) (*os.File, error) {
	dir, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
		if i < len(parts)-1 {
			flags |= unix.O_DIRECTORY
		}
		next, e := unix.Openat(dir, part, flags, 0)
		unix.Close(dir)
		if e != nil {
			return nil, e
		}
		dir = next
	}
	return os.NewFile(uintptr(dir), "snapshot"), nil
}
