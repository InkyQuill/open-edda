package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func reviewCommand(t *testing.T, args ...string) reviewResponse {
	t.Helper()
	var out, errout bytes.Buffer
	if err := run(args, &out, &errout); err != nil {
		t.Fatalf("%v: %v %s", args, err, errout.String())
	}
	var r reviewResponse
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("invalid response %q: %v", out.String(), err)
	}
	return r
}
func TestStructuredReviewKeepsPairedFilesAndRejectsStale(t *testing.T) {
	a, b, _, _ := updatePair(t)
	writeUpdateFile(t, a, "chapter.md.review.json", "local review")
	writeUpdateFile(t, b, "chapter.md", "remote chapter")
	runSyncTest(t, "send", b)
	r := reviewCommand(t, "take", a, "--prepare-only", "--json")
	if r.Phase != "ready" || r.Revision == "" || len(r.Conflicts) != 2 {
		t.Fatalf("unexpected review: %+v", r)
	}
	assertUpdateFile(t, a, "chapter.md", "base chapter")
	assertUpdateFile(t, a, "chapter.md.review.json", "local review")
	choices := map[string]string{}
	for _, c := range r.Conflicts {
		if c.Pair != "chapter.md" {
			t.Fatalf("wrong pair: %+v", c)
		}
		choices[c.Path] = "local"
	}
	data, _ := json.Marshal(choices)
	f := filepath.Join(t.TempDir(), "choices.json")
	if err := os.WriteFile(f, data, 0600); err != nil {
		t.Fatal(err)
	}
	writeUpdateFile(t, a, "chapter.md", "changed after review")
	if err := run([]string{"resolve", a, "--json", "--expected-revision", r.Revision, "--choices-json", f, "--apply"}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("stale review accepted")
	}
	assertUpdateFile(t, a, "chapter.md", "changed after review")
	assertUpdateFile(t, a, "chapter.md.review.json", "local review")
	writeUpdateFile(t, a, "chapter.md", "base chapter")
	r = reviewCommand(t, "conflicts", a, "--json")
	var out bytes.Buffer
	if err := run([]string{"resolve", a, "--json", "--expected-revision", r.Revision, "--choices-json", f, "--apply"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	assertUpdateFile(t, a, "chapter.md", "base chapter")
	assertUpdateFile(t, a, "chapter.md.review.json", "local review")
}

func TestStructuredReviewRejectsAlteredEvidence(t *testing.T) {
	for _, target := range []string{"snapshot", "plan"} {
		t.Run(target, func(t *testing.T) {
			a, b, _, _ := updatePair(t)
			writeUpdateFile(t, a, "chapter.md", "local")
			writeUpdateFile(t, b, "chapter.md", "remote")
			runSyncTest(t, "send", b)
			r := reviewCommand(t, "take", a, "--prepare-only", "--json")
			state, err := readCheckout(a)
			if err != nil {
				t.Fatal(err)
			}
			choices := filepath.Join(t.TempDir(), "choices.json")
			if err = os.WriteFile(choices, []byte(`{"chapter.md":"remote"}`), 0600); err != nil {
				t.Fatal(err)
			}
			if target == "snapshot" {
				writeUpdateFile(t, filepath.Join(a, ".edda", state.Update, "remote"), "chapter.md", "tampered")
			} else {
				p, err := loadUpdate(a, state)
				if err != nil {
					t.Fatal(err)
				}
				p.Choices["chapter.md"] = "local"
				if err = saveUpdate(a, state, p); err != nil {
					t.Fatal(err)
				}
			}
			if err = run([]string{"resolve", a, "--json", "--expected-revision", r.Revision, "--choices-json", choices, "--apply"}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
				t.Fatal("altered evidence accepted")
			}
			assertUpdateFile(t, a, "chapter.md", "local")
		})
	}
}

func TestPrepareReviewUpgradesAndRefreshes(t *testing.T) {
	a, b, _, _ := updatePair(t)
	writeUpdateFile(t, a, "chapter.md", "local")
	writeUpdateFile(t, b, "chapter.md", "remote")
	runSyncTest(t, "send", b)
	if err := run([]string{"take", a}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected legacy conflict")
	}
	old, err := readCheckout(a)
	if err != nil {
		t.Fatal(err)
	}
	r := reviewCommand(t, "take", a, "--prepare-only", "--json")
	next, err := readCheckout(a)
	if err != nil || next.Update == old.Update {
		t.Fatal("legacy plan was not upgraded", err)
	}
	if _, err = os.Stat(filepath.Join(a, ".edda", old.Update)); err != nil {
		t.Fatal("legacy evidence lost", err)
	}
	writeUpdateFile(t, a, "chapter.md", "fresh local")
	refreshed := reviewCommand(t, "take", a, "--prepare-only", "--json")
	if refreshed.Revision == r.Revision {
		t.Fatal("revision did not change")
	}
	if refreshed.Conflicts[0].Versions["local"].Text != "fresh local" {
		t.Fatal("fresh local text missing")
	}
	choices := filepath.Join(t.TempDir(), "choices.json")
	if err = os.WriteFile(choices, []byte(`{"chapter.md":"local"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err = run([]string{"resolve", a, "--json", "--expected-revision", refreshed.Revision, "--choices-json", choices, "--apply"}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	assertUpdateFile(t, a, "chapter.md", "fresh local")
}

func TestStructuredReviewInterruptedApplyRemainsRecoverable(t *testing.T) {
	a, b, _, _ := updatePair(t)
	writeUpdateFile(t, a, "chapter.md", "local")
	writeUpdateFile(t, b, "chapter.md", "remote")
	runSyncTest(t, "send", b)
	reviewCommand(t, "take", a, "--prepare-only", "--json")
	state, err := readCheckout(a)
	if err != nil {
		t.Fatal(err)
	}
	p, err := loadUpdate(a, state)
	if err != nil {
		t.Fatal(err)
	}
	p.Choices["chapter.md"] = "remote"
	if err = saveUpdate(a, state, p); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestUpdateCrashHelper$")
	cmd.Env = append(os.Environ(), "EDDA_TEST_UPDATE_ROOT="+a, "EDDA_TEST_UPDATE_PHASE=install")
	output, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 23 {
		t.Fatalf("%v: %s", err, output)
	}
	preview := reviewCommand(t, "take", a, "--prepare-only", "--json")
	if preview.Phase != "applying" {
		t.Fatalf("unexpected phase %s", preview.Phase)
	}
	current, err := readCheckout(a)
	if err != nil || current.Update != state.Update {
		t.Fatal("preview changed recovery state", err)
	}
	runSyncTest(t, "take", a)
	assertUpdateFile(t, a, "chapter.md", "local")
}

func TestPrepareReviewIdenticalRemoteTreeDoesNotPublishPlan(t *testing.T) {
	a, b, _, _ := updatePair(t)
	writeUpdateFile(t, b, "chapter.md", "intermediate")
	runSyncTest(t, "send", b)
	writeUpdateFile(t, b, "chapter.md", "base chapter")
	runSyncTest(t, "send", b)
	before, err := readCheckout(a)
	if err != nil {
		t.Fatal(err)
	}
	r := reviewCommand(t, "take", a, "--prepare-only", "--json")
	if r.Phase != "none" {
		t.Fatalf("unexpected phase %q", r.Phase)
	}
	after, err := readCheckout(a)
	if err != nil || after.Update != "" || after.Base.ID != before.Base.ID {
		t.Fatal("empty review changed checkout", err)
	}
	assertUpdateFile(t, a, "chapter.md", "base chapter")
}
