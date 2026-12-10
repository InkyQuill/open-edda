package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTakeChangesOnlySelectedNestedFiles(t *testing.T) {
	a, b, _, _ := updatePair(t)
	writeUpdateFile(t, b, "kb/unchanged.bin", strings.Repeat("x", 2<<20))
	runSyncTest(t, "send", b)
	runSyncTest(t, "take", a)
	stable, err := os.Stat(filepath.Join(a, "kb/unchanged.bin"))
	if err != nil {
		t.Fatal(err)
	}
	parent, err := os.Stat(filepath.Join(a, "kb"))
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(filepath.Join(a, "kb/person.md"))
	if err != nil {
		t.Fatal(err)
	}
	writeUpdateFile(t, a, "kb/.env", "excluded secret")
	writeUpdateFile(t, a, "chapter.md", "unsent local edit")
	writeUpdateFile(t, b, "kb/person.md", "changed")
	runSyncTest(t, "send", b)
	output := runSyncTest(t, "take", a)
	now, err := os.Stat(filepath.Join(a, "kb/unchanged.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(stable, now) || stable.ModTime() != now.ModTime() {
		t.Fatal("unchanged sibling replaced or touched")
	}
	now, err = os.Stat(filepath.Join(a, "kb"))
	if err != nil || !os.SameFile(parent, now) {
		t.Fatal("parent directory replaced", err)
	}
	assertUpdateFile(t, a, "chapter.md", "unsent local edit")
	assertUpdateFile(t, a, "kb/.env", "excluded secret")
	assertUpdateFile(t, a, "kb/person.md", "changed")
	if strings.Contains(output, "Saving recovery snapshot") || strings.Contains(output, "Preparing version files") || strings.Contains(output, "Preparing conflict") {
		t.Fatal(output)
	}
	dirs, err := filepath.Glob(filepath.Join(a, ".edda", "update-*"))
	if err != nil {
		t.Fatal(err)
	}
	var latest string
	for _, dir := range dirs {
		info, err := os.Stat(filepath.Join(dir, "backup", "kb/person.md"))
		if err == nil && os.SameFile(original, info) {
			latest = dir
		}
	}
	if latest == "" {
		t.Fatal("original inode not retained in recovery backup")
	}
	for _, folder := range []string{"local", "base", "remote", "result", "backup"} {
		if _, err := os.Stat(filepath.Join(latest, folder, "kb/unchanged.bin")); !os.IsNotExist(err) {
			t.Fatalf("copied unchanged content into %s: %v", folder, err)
		}
	}
	// Installing a file must not make retained incoming evidence share writable bytes.
	writeUpdateFile(t, a, "kb/person.md", "edit after update")
	assertUpdateFile(t, filepath.Join(latest, "remote"), "kb/person.md", "changed")
	before := len(dirs)
	runSyncTest(t, "take", a)
	dirs, _ = filepath.Glob(filepath.Join(a, ".edda", "update-*"))
	if len(dirs) != before {
		t.Fatal("no-op take created a transaction")
	}
}

func TestTakeStagesOnlyConflictBase(t *testing.T) {
	a, b, _, _ := updatePair(t)
	writeUpdateFile(t, a, "chapter.md", "local")
	writeUpdateFile(t, b, "chapter.md", "remote")
	runSyncTest(t, "send", b)
	if err := run([]string{"take", a}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected conflict")
	}
	state, err := readCheckout(a)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a, ".edda", state.Update)
	for folder, want := range map[string]string{"local": "local", "remote": "remote", "base": "base chapter"} {
		assertUpdateFile(t, filepath.Join(dir, folder), "chapter.md", want)
		if _, err := os.Stat(filepath.Join(dir, folder, "notes.md")); !os.IsNotExist(err) {
			t.Fatalf("unrelated file staged in %s: %v", folder, err)
		}
	}
	// Corrupt incoming bytes after preparation: resolution must not install them.
	writeUpdateFile(t, filepath.Join(dir, "remote"), "chapter.md", "broken")
	runSyncTest(t, "resolve", a, "--path", "chapter.md", "--use", "remote")
	if err := run([]string{"take", a}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("installed corrupted staged bytes")
	}
	assertUpdateFile(t, a, "chapter.md", "local")
}

func TestTakeStructuralUpdates(t *testing.T) {
	for _, kind := range []string{"file-to-directory", "directory-to-file", "delete-directory", "new-directory"} {
		t.Run(kind, func(t *testing.T) {
			a, b, _, _ := updatePair(t)
			switch kind {
			case "file-to-directory":
				if err := os.Remove(filepath.Join(b, "chapter.md")); err != nil {
					t.Fatal(err)
				}
				writeUpdateFile(t, b, "chapter.md/child.md", "child")
			case "directory-to-file":
				if err := os.RemoveAll(filepath.Join(b, "kb")); err != nil {
					t.Fatal(err)
				}
				writeUpdateFile(t, b, "kb", "replacement")
			case "delete-directory":
				if err := os.RemoveAll(filepath.Join(b, "kb")); err != nil {
					t.Fatal(err)
				}
			case "new-directory":
				writeUpdateFile(t, b, "new/deep/child.md", "child")
			}
			runSyncTest(t, "send", b)
			runSyncTest(t, "take", a)
			switch kind {
			case "file-to-directory":
				assertUpdateFile(t, a, "chapter.md/child.md", "child")
			case "directory-to-file":
				assertUpdateFile(t, a, "kb", "replacement")
			case "delete-directory":
				if _, err := os.Stat(filepath.Join(a, "kb")); !os.IsNotExist(err) {
					t.Fatal("directory remains", err)
				}
			case "new-directory":
				assertUpdateFile(t, a, "new/deep/child.md", "child")
			}
		})
	}
}

func TestNestedRecoveryPreservesPostCrashEditsAndSiblings(t *testing.T) {
	a, b, _, _ := updatePair(t)
	writeUpdateFile(t, a, "kb/person.md", "local")
	writeUpdateFile(t, b, "kb/person.md", "remote")
	runSyncTest(t, "send", b)
	if err := run([]string{"take", a}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected conflict")
	}
	runSyncTest(t, "resolve", a, "--path", "kb/person.md", "--use", "remote")
	state, err := readCheckout(a)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestUpdateCrashHelper$")
	cmd.Env = append(os.Environ(), "EDDA_TEST_UPDATE_ROOT="+a, "EDDA_TEST_UPDATE_PHASE=install")
	output, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 23 {
		t.Fatalf("%v: %s", err, output)
	}
	state, err = readCheckout(a)
	if err != nil {
		t.Fatal(err)
	}
	if state.Update == "" {
		t.Fatal("missing recovery reference")
	}
	writeUpdateFile(t, a, "kb/person.md", "edited after interruption")
	writeUpdateFile(t, a, "kb/sibling.md", "new sibling after interruption")
	runSyncTest(t, "take", a)
	assertUpdateFile(t, a, "kb/person.md", "local")
	assertUpdateFile(t, a, "kb/sibling.md", "new sibling after interruption")
	displaced, err := filepath.Glob(filepath.Join(a, ".edda", state.Update, "displaced", "kb", "person.md-*"))
	if err != nil || len(displaced) != 1 {
		t.Fatal("displaced edit missing", err)
	}
	data, err := os.ReadFile(displaced[0])
	if err != nil || string(data) != "edited after interruption" {
		t.Fatal("lost edit", err)
	}
}

func TestIncrementalUnitsDoNotOverlapAcrossLexicalSiblings(t *testing.T) {
	before := []localNode{{Path: "a", Kind: "directory"}, {Path: "a/x", Kind: "file"}, {Path: "a-", Kind: "file"}}
	units := incrementalUnits(before, nil)
	if len(units) != 2 || units[0].Name != "a" || units[1].Name != "a-" {
		t.Fatalf("overlapping units: %+v", units)
	}
}

func TestRenameRefusesSymlinkParent(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeUpdateFile(t, outside, "file", "untouched")
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := renameNoReplace(filepath.Join(root, "link", "file"), filepath.Join(root, "moved")); err == nil {
		t.Fatal("followed symlink parent")
	}
	assertUpdateFile(t, outside, "file", "untouched")
}

func TestTakeLargeTreeStagesOnlyChangedContent(t *testing.T) {
	a, b, _, _ := updatePair(t)
	for i := 0; i < 256; i++ {
		writeUpdateFile(t, b, fmt.Sprintf("kb/assets/%04d.bin", i), strings.Repeat("x", 64<<10))
	}
	runSyncTest(t, "send", b)
	runSyncTest(t, "take", a)
	writeUpdateFile(t, b, "kb/person.md", "one small update")
	runSyncTest(t, "send", b)
	start := time.Now()
	output := runSyncTest(t, "take", a)
	elapsed := time.Since(start)
	marker := "Backups: "
	offset := strings.LastIndex(output, marker)
	if offset < 0 {
		t.Fatal(output)
	}
	dir := strings.TrimSpace(output[offset+len(marker):])
	var stagedBytes int64
	for _, folder := range []string{"local", "base", "remote", "result", "backup"} {
		err := filepath.WalkDir(filepath.Join(dir, folder), func(name string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type().IsRegular() {
				info, err := entry.Info()
				if err != nil {
					return err
				}
				if filepath.Base(name) != "checkout.json" {
					stagedBytes += info.Size()
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// Incoming evidence plus the moved original. The result has been renamed
	// into place; none of the 16 MiB unchanged tree belongs in this transaction.
	want := int64(len("one small update") + len("base person"))
	if stagedBytes != want {
		t.Fatalf("retained %d bytes for a %d-byte change", stagedBytes, len("one small update"))
	}
	t.Logf("256 unchanged files / 16 MiB: take=%s, retained contents=%d bytes", elapsed, stagedBytes)
}
