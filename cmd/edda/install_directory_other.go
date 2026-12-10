//go:build !linux && !darwin && !windows

package main

import "errors"

func installDirectoryNoReplace(from, to string) error {
	return errors.New("safe snapshot installation is not supported on this OS")
}
