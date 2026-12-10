package main

import (
	"golang.org/x/sys/unix"
	"os"
)

func cloneFile(out, in *os.File) error {
	return unix.IoctlFileClone(int(out.Fd()), int(in.Fd()))
}
