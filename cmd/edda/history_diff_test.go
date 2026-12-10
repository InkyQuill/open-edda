package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/InkyQuill/open-edda/project"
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

func TestHistoryDiffCanKeepAvailableSideWhenObjectIsMissing(t *testing.T) {
	const original = "saved chapter"
	entry := project.TreeEntry{ID: "chapter", Kind: "file", Path: "chapter.md", Bytes: int64(len(original)), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(original)))}
	var missing atomic.Value
	var objectStatus atomic.Int32
	objectStatus.Store(http.StatusNotFound)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, version := range []string{"a", "b"} {
			switch {
			case strings.HasSuffix(r.URL.Path, "/versions/"+version):
				_ = json.NewEncoder(w).Encode(project.ProjectVersion{ID: version, ProjectID: "p", Entries: []project.TreeEntry{entry}})
				return
			case strings.HasSuffix(r.URL.Path, "/versions/"+version+"/entries/chapter"):
				if version == missing.Load() {
					status := int(objectStatus.Load())
					w.WriteHeader(status)
					if status == http.StatusOK {
						_, _ = fmt.Fprint(w, "wrong bytes")
					}
				} else {
					_, _ = fmt.Fprint(w, original)
				}
				return
			}
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	t.Setenv("OPEN_EDDA_TOKEN", "test-token")
	root := t.TempDir()
	writeUpdateFile(t, root, ".edda/checkout.json", fmt.Sprintf(`{"schema":1,"server":%q,"base":{"id":"b","projectId":"p"}}`, server.URL))
	args := []string{root, "--from", "a", "--to", "b", "--entry", "chapter", "--json"}
	for _, unavailable := range []string{"b", "a"} {
		missing.Store(unavailable)
		var output bytes.Buffer
		if err := runNetworkDiff(args, &output); err == nil || output.Len() != 0 {
			t.Fatal("strict diff accepted missing object")
		}
		if err := runNetworkDiff(append(args, "--allow-unavailable"), &output); err != nil {
			t.Fatal(err)
		}
		var reply struct {
			From historyContent `json:"from_content"`
			To   historyContent `json:"to_content"`
		}
		if err := json.Unmarshal(output.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		available, absent := reply.From, reply.To
		if unavailable == "a" {
			available, absent = absent, available
		}
		if available.Kind != "text" || available.Text == nil || *available.Text != original || absent.Kind != "unavailable" || absent.Text != nil {
			t.Fatalf("unexpected diff: %s", output.Bytes())
		}
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusInternalServerError, http.StatusOK} {
		objectStatus.Store(int32(status))
		var output bytes.Buffer
		if err := runNetworkDiff(append(args, "--allow-unavailable"), &output); err == nil || output.Len() != 0 {
			t.Fatalf("partial diff accepted HTTP %d or invalid data", status)
		}
	}
}
