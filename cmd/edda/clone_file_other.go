//go:build !linux

package main

import (
	"errors"
	"os"
)

func cloneFile(out, in *os.File) error { return errors.ErrUnsupported }
