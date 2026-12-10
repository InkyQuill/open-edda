//go:build !linux

package main

import (
	"errors"
	"io"
)

func runBackup(command string, args []string, output io.Writer) error {
	return errors.New("server backup operations are supported only on Linux")
}
