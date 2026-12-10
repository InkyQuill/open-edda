package main

import (
	"errors"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func renameNoReplace(from, to string) error {
	return renameNoReplaceChecked(from, to, nil)
}

func renameNoReplaceChecked(from, to string, checkSource func(int, string) error) error {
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
	fromName := filepath.Base(from)
	if checkSource != nil {
		if err := checkSource(fromFD, fromName); err != nil {
			return err
		}
	}
	return unix.Renameat2(fromFD, fromName, toFD, filepath.Base(to), unix.RENAME_NOREPLACE)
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

func (id *moveSourceIdentity) checkAt(parent int, name string) error {
	var stat unix.Stat_t
	if err := unix.Fstatat(parent, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil ||
		stat.Mode&unix.S_IFMT != unix.S_IFREG || uint64(stat.Dev) != id.Dev || uint64(stat.Ino) != id.Ino {
		return errors.New("expected move file changed; inspect files before retrying")
	}
	return nil
}

func (id *moveSourceIdentity) checkPath(name string) error {
	parent, err := openRenameParent(name)
	if err != nil {
		return err
	}
	defer unix.Close(parent)
	return id.checkAt(parent, filepath.Base(name))
}
