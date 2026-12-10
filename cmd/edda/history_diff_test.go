package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistoryDiffReadsSavedBytesWithoutChangingCheckout(t *testing.T) {
	root, _, _, _ := updatePair(t)
	old, err := readCheckout(root)
	if err != nil {
		t.Fatal(err)
	}
	writeUpdateFile(t, root, "chapter.md", "\uFEFFГлава 🙂\r\nКонец")
	writeUpdateFile(t, root, "binary", "\xff")
	writeUpdateFile(t, root, "large", strings.Repeat("x", historyTextLimit+1))
	runSyncTest(t, "send", root)
	next, err := readCheckout(root)
	if err != nil {
		t.Fatal(err)
	}
	writeUpdateFile(t, root, "chapter.md", "dirty local draft")
	before, err := os.ReadFile(checkoutPath(root))
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"diff", root, "--from", old.Base.ID, "--to", next.Base.ID, "--json"}
	var list struct {
		historyDiff
		Files []historyFile
	}
	if err := json.Unmarshal([]byte(runSyncTest(t, args...)), &list); err != nil {
		t.Fatal(err)
	}
	if list.SchemaVersion != 1 || list.Project != next.Base.ProjectID || list.From != old.Base.ID || list.To != next.Base.ID {
		t.Fatalf("incorrect comparison header: %+v", list.historyDiff)
	}
	expected := map[string]string{"chapter.md": "text", "binary": "binary", "large": "too_large"}
	for _, f := range list.Files {
		if f.To == nil {
			continue
		}
		kind, ok := expected[f.To.Path]
		if !ok {
			continue
		}
		var reply struct {
			File historyFile
			To   *historyContent `json:"to_content"`
		}
		out := runSyncTest(t, append(args, "--entry", f.ID)...)
		if err := json.Unmarshal([]byte(out), &reply); err != nil {
			t.Fatal(err)
		}
		if reply.File.ID != f.ID || reply.To == nil || reply.To.Kind != kind {
			t.Fatalf("incorrect content status for %s", f.To.Path)
		}
		if kind == "text" && (reply.To.Text == nil || *reply.To.Text != "\uFEFFГлава 🙂\r\nКонец") {
			t.Fatal("historical text changed")
		}
		delete(expected, f.To.Path)
	}
	if len(expected) != 0 {
		t.Fatalf("missing files: %v", expected)
	}
	after, err := os.ReadFile(checkoutPath(root))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("checkout metadata changed")
	}
	assertUpdateFile(t, root, "chapter.md", "dirty local draft")
	if _, err := os.Stat(filepath.Join(root, ".edda", "update-fixture")); !os.IsNotExist(err) {
		t.Fatal("diff created update state")
	}
}
