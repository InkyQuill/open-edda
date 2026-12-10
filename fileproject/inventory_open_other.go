//go:build !unix

package fileproject

import (
	"errors"
	"os"
)

func openInventoryEntry(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}
func openDigestIndex(name string) (*os.File, error) {
	return nil, errors.ErrUnsupported
}
