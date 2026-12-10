//go:build !linux

package main

import "errors"

func renameNoReplace(from, to string) error {
	return errors.New("confined update installation is supported only on Linux")
}
