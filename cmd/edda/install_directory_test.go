//go:build linux || darwin || windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotInstallCannotReplaceCompetingDestination(t *testing.T) {
	parent := t.TempDir()
	stage := filepath.Join(parent, "stage")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "finished"), []byte("complete snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"file", "empty-directory", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			target := filepath.Join(parent, kind)
			var err error
			switch kind {
			case "file":
				err = os.WriteFile(target, []byte("current work"), 0600)
			case "empty-directory":
				err = os.Mkdir(target, 0700)
			case "symlink":
				if err = os.Symlink(filepath.Join(parent, "missing"), target); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(target)
			if err != nil {
				t.Fatal(err)
			}
			if err := installDirectoryNoReplace(stage, target); err == nil {
				t.Fatal("installation replaced existing target")
			}
			after, err := os.Lstat(target)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("destination changed: %v", err)
			}
		})
	}
	destination := filepath.Join(parent, "new")
	if err := installDirectoryNoReplace(stage, destination); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(destination, "finished")); err != nil || string(data) != "complete snapshot" {
		t.Fatalf("installed snapshot not intact: %q, %v", data, err)
	}
}
