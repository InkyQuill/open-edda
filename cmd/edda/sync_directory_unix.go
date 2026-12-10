//go:build !windows

package main

import "os"

func syncDirectory(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func makeSnapshotStage(parent string) (string, error) {
	return os.MkdirTemp(parent, ".edda-get-")
}
