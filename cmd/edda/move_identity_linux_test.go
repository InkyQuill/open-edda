package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func moveIdentityToken(t *testing.T, name string) (string, uint64, uint64) {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Lstat(name, &stat); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino), uint64(stat.Dev), uint64(stat.Ino)
}

func TestGuardedMoveWithExpectedSource(t *testing.T) {
	root, _, _, _ := updatePair(t)
	source := filepath.Join(root, "chapter.md")
	token, _, _ := moveIdentityToken(t, source)
	runSyncTest(t, "move", root, "--from", "chapter.md", "--to", "renamed.md", "--expect-source", token)
	actual, _, _ := moveIdentityToken(t, filepath.Join(root, "renamed.md"))
	if actual != token {
		t.Fatal("move changed file identity")
	}
}

func TestGuardedMoveChecksCheckout(t *testing.T) {
	root, _, _, _ := updatePair(t)
	source := filepath.Join(root, "chapter.md")
	token, _, _ := moveIdentityToken(t, source)
	original, err := os.ReadFile(checkoutPath(root))
	if err != nil {
		t.Fatal(err)
	}
	state, err := readCheckout(root)
	if err != nil {
		t.Fatal(err)
	}
	state.Base.ProjectID = "another-project"
	if err := writePrivateJSON(checkoutPath(root), state); err != nil {
		t.Fatal(err)
	}
	replacement, err := os.ReadFile(checkoutPath(root))
	if err != nil {
		t.Fatal(err)
	}

	args := []string{"move", root, "--from", "chapter.md", "--to", "renamed.md", "--expect-source", token, "--expect-checkout-sha256"}
	err = run(append(args, fmt.Sprintf("%x", sha256.Sum256(original))), &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "checkout registration changed") {
		t.Fatalf("expected registration mismatch, got %v", err)
	}
	current, err := os.ReadFile(checkoutPath(root))
	if err != nil || !bytes.Equal(current, replacement) {
		t.Fatalf("replacement registration was not preserved: %v", err)
	}
	actual, _, _ := moveIdentityToken(t, source)
	if actual != token {
		t.Fatal("source identity changed on refusal")
	}
	if _, err := os.Lstat(filepath.Join(root, "renamed.md")); !os.IsNotExist(err) {
		t.Fatalf("destination must not exist after refusal: %v", err)
	}

	runSyncTest(t, append(args, fmt.Sprintf("%x", sha256.Sum256(replacement)))...)
	actual, _, _ = moveIdentityToken(t, filepath.Join(root, "renamed.md"))
	if actual != token {
		t.Fatal("move changed file identity")
	}
}

func TestGuardedMoveRecoveryRejectsReplacement(t *testing.T) {
	for _, pathReplaced := range []string{"chapter.md", "renamed.md"} {
		t.Run(pathReplaced, func(t *testing.T) {
			root, _, _, _ := updatePair(t)
			state, err := readCheckout(root)
			if err != nil {
				t.Fatal(err)
			}
			_, dev, ino := moveIdentityToken(t, filepath.Join(root, "chapter.md"))
			entries := state.Base.Entries
			for i := range entries {
				if entries[i].Path == "chapter.md" {
					entries[i].Path = "renamed.md"
				}
			}
			// A persisted intent is the state between starting the operation
			// and committing its metadata. Use the on-disk contract directly.
			state.Move = &pendingMove{From: "chapter.md", To: "renamed.md", Entries: entries}
			data, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			var journal map[string]any
			if err := json.Unmarshal(data, &journal); err != nil {
				t.Fatal(err)
			}
			journal["schema"] = 2
			journal["move"].(map[string]any)["expected_source"] = map[string]uint64{"dev": dev, "ino": ino}
			if err := writePrivateJSON(checkoutPath(root), journal); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(root, "chapter.md"), filepath.Join(root, "original.md")); err != nil {
				t.Fatal(err)
			}
			// Identical bytes must not make a different inode eligible.
			writeUpdateFile(t, root, pathReplaced, "base chapter")
			err = run([]string{"move", root}, &bytes.Buffer{}, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "expected move file changed") {
				t.Fatalf("recovery must refuse the replacement, got %v", err)
			}
			assertUpdateFile(t, root, "original.md", "base chapter")
			assertUpdateFile(t, root, pathReplaced, "base chapter")
			other := "renamed.md"
			if pathReplaced == other {
				other = "chapter.md"
			}
			if _, err := os.Lstat(filepath.Join(root, other)); !os.IsNotExist(err) {
				t.Fatalf("unexpected second path: %v", err)
			}
			current, err := readCheckout(root)
			if err != nil || current.Move == nil || current.Schema != 2 {
				t.Fatalf("recovery committed journal: %#v, %v", current.Move, err)
			}
		})
	}
}
