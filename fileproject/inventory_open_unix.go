//go:build unix

package fileproject

import (
	"os"
	"syscall"
)

func openInventoryEntry(root *os.Root, name string) (*os.File, error) {
	// Nonblocking protects against a regular file being swapped for a FIFO.
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
func openDigestIndex(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
