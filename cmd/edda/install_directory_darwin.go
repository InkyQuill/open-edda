package main

import "golang.org/x/sys/unix"

func installDirectoryNoReplace(from, to string) error {
	return unix.RenamexNp(from, to, unix.RENAME_EXCL)
}
