package main

import (
	"golang.org/x/sys/unix"
	"path/filepath"
	"strings"
)

func renameNoReplace(from, to string) error {
	fromFD, err := openRenameParent(from)
	if err != nil {
		return err
	}
	defer unix.Close(fromFD)
	toFD, err := openRenameParent(to)
	if err != nil {
		return err
	}
	defer unix.Close(toFD)
	return unix.Renameat2(fromFD, filepath.Base(from), toFD, filepath.Base(to), unix.RENAME_NOREPLACE)
}

// Resolve each parent without following symlinks, then rename relative to pinned
// directory descriptors. A swapped nested parent must not redirect recovery.
func openRenameParent(name string) (int, error) {
	absolute, err := filepath.Abs(filepath.Dir(name))
	if err != nil {
		return -1, err
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(absolute, "/"), "/") {
		if part == "" {
			continue
		}
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = next
	}
	return fd, nil
}
