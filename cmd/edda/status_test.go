package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func readStatus(t *testing.T, root string, args ...string) (projectStatus, string, error) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	command := append([]string{"status", root, "--json"}, args...)
	err := run(command, &out, &diagnostic)
	var result projectStatus
	if decodeErr := json.Unmarshal(out.Bytes(), &result); decodeErr != nil {
		t.Fatalf("invalid JSON: %v: %s; command error: %v", decodeErr, &out, err)
	}
	if bytes.Contains(out.Bytes(), []byte("\x1b")) {
		t.Fatal("terminal controls in JSON")
	}
	return result, diagnostic.String(), err
}

func TestOnlineStatusChecksManifestWithoutTakingOrSending(t *testing.T) {
	var manifests, downloads, mutations atomic.Int64
	server, id, _, _ := importTestServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/versions/current") {
				manifests.Add(1)
			}
			if strings.Contains(r.URL.Path, "/entries/") {
				downloads.Add(1)
			}
			if r.Method != "GET" {
				mutations.Add(1)
			}
			next.ServeHTTP(w, r)
		})
	})
	a, b := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
	runSyncTest(t, "get", a, "--server", server, "--project", id)
	writeUpdateFile(t, a, "chapter.md", "base")
	runSyncTest(t, "send", a)
	runSyncTest(t, "get", b, "--server", server, "--project", id)
	writeUpdateFile(t, a, "local.md", "unsent")
	writeUpdateFile(t, b, "chapter.md", "remote")
	runSyncTest(t, "send", b)
	before, err := readCheckout(a)
	if err != nil {
		t.Fatal(err)
	}
	manifests.Store(0)
	downloads.Store(0)
	mutations.Store(0)
	result, diagnostic, err := readStatus(t, a)
	if err != nil {
		t.Fatal(err)
	}
	if result.Schema != 1 || result.Remote.State != "checked" || !result.Remote.Advanced || result.Remote.CheckedAt == nil || result.Local.Added != 1 || result.Remote.Changes.Modified != 1 || len(result.Conflicts) != 0 {
		t.Fatalf("wrong status: %+v", result)
	}
	if diagnostic != "" {
		t.Fatalf("JSON progress noise: %s", diagnostic)
	}
	if manifests.Load() != 1 || downloads.Load() != 0 || mutations.Load() != 0 {
		t.Fatalf("unexpected work: manifests=%d downloads=%d mutations=%d", manifests.Load(), downloads.Load(), mutations.Load())
	}
	after, err := readCheckout(a)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("status changed acknowledged state", err)
	}
	assertUpdateFile(t, a, "chapter.md", "base")
	assertUpdateFile(t, a, "local.md", "unsent")
	dirs, _ := filepath.Glob(filepath.Join(a, ".edda", "update-*"))
	if len(dirs) != 0 {
		t.Fatal("status prepared an update")
	}
	result, _, err = readStatus(t, a, "--offline")
	if err != nil || result.Remote.State != "offline" || result.Remote.Changes != nil || manifests.Load() != 1 {
		t.Fatal("offline status accessed server or claimed a remote result", err)
	}
	writeUpdateFile(t, a, "chapter.md", "local")
	result, _, err = readStatus(t, a)
	if err != nil || len(result.Conflicts) != 1 || result.Conflicts[0] != "chapter.md" {
		t.Fatalf("missing overlapping change: %+v %v", result, err)
	}
}

func TestStatusTimeoutFallbackAndStrictOnline(t *testing.T) {
	var stall atomic.Bool
	server, id, _, _ := importTestServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if stall.Load() && strings.HasSuffix(r.URL.Path, "/versions/current") {
				<-r.Context().Done()
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	root := filepath.Join(t.TempDir(), "book")
	runSyncTest(t, "get", root, "--server", server, "--project", id)
	writeUpdateFile(t, root, "local.md", "local")
	stall.Store(true)
	for _, strict := range []bool{false, true} {
		args := []string{"--timeout", "20ms"}
		if strict {
			args = append(args, "--online")
		}
		start := time.Now()
		result, diagnostic, err := readStatus(t, root, args...)
		if (err != nil) != strict {
			t.Fatalf("wrong exit behavior: strict=%v err=%v", strict, err)
		}
		if time.Since(start) > time.Second {
			t.Fatal("status ignored request deadline")
		}
		if result.Remote.State != "unavailable" || result.Remote.Changes != nil || result.Local.Added != 1 || (!strict && !strings.Contains(diagnostic, "timed out")) {
			t.Fatalf("misleading fallback: %+v %s", result, diagnostic)
		}
	}
	result, diagnostic, err := readStatus(t, root, "--offline")
	if err != nil || result.Remote.State != "offline" || diagnostic != "" {
		t.Fatal(result, diagnostic, err)
	}
}

func TestStatusExplainsAuthenticationAndPlainSummary(t *testing.T) {
	var reject atomic.Bool
	server, id, _, _ := importTestServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if reject.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	root := filepath.Join(t.TempDir(), "my-book")
	runSyncTest(t, "get", root, "--server", server, "--project", id)
	reject.Store(true)
	result, diagnostic, err := readStatus(t, root)
	if err != nil || result.Remote.State != "authentication_required" || !strings.Contains(diagnostic, "edda login") {
		t.Fatal(result, diagnostic, err)
	}
	var out, progress bytes.Buffer
	if err := run([]string{"status", root}, &out, &progress); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if strings.Contains(text, "Everything is up to date") || !strings.Contains(text, "Unknown") || strings.Contains(text, id) || strings.Contains(text, "Excluded") {
		t.Fatalf("misleading or noisy summary: %s", text)
	}
	if strings.ContainsAny(text, "\x1b\r") {
		t.Fatal("controls in redirected output")
	}
	if !strings.Contains(progress.String(), "Warning:") {
		t.Fatal("missing diagnostic warning")
	}
}

func TestSyncSeparatesProgressAndResultStreams(t *testing.T) {
	a, b, _, _ := updatePair(t)
	writeUpdateFile(t, b, "chapter.md", "incoming")
	runSyncTest(t, "send", b)
	var out, diagnostic bytes.Buffer
	if err := run([]string{"take", a}, &out, &diagnostic); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Server changes received") || strings.Contains(out.String(), "Preparing") || strings.Contains(out.String(), "Scanning") {
		t.Fatalf("progress leaked to stdout: %s", &out)
	}
	if !strings.Contains(diagnostic.String(), "Preparing incoming changes") || strings.ContainsAny(diagnostic.String(), "\x1b\r") {
		t.Fatalf("bad redirected progress: %s", &diagnostic)
	}
	out.Reset()
	diagnostic.Reset()
	if err := run([]string{"send", a, "--quiet"}, &out, &diagnostic); err != nil {
		t.Fatal(err)
	}
	if diagnostic.Len() != 0 {
		t.Fatalf("quiet progress: %s", &diagnostic)
	}
}

func TestStatusJSONIsStableWithNoChangesAndRejectsBadOptions(t *testing.T) {
	a, _, _, _ := updatePair(t)
	result, _, err := readStatus(t, a)
	if err != nil || result.Remote.Advanced || result.Local.total() != 0 || result.Remote.Changes.total() != 0 || result.Next != "Everything is up to date." {
		t.Fatal(result, err)
	}
	for _, args := range [][]string{{"--online", "--offline"}, {"--timeout", "0s"}} {
		if err := run(append([]string{"status", a}, args...), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Fatal("accepted contradictory options", args)
		}
	}
	// JSON must remain JSON even if the caller has a presentation preference.
	var out bytes.Buffer
	if err := run([]string{"--no-color", "status", a, "--json", "--offline"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(out.Bytes()) {
		t.Fatal(out.String())
	}
	if _, err := os.Stat(filepath.Join(a, ".edda", "checkout.json")); err != nil {
		t.Fatal(err)
	}
}

func TestStatusRecognizesLocalFilesAlreadyMatchingIncomingVersion(t *testing.T) {
	a, b, _, _ := updatePair(t)
	writeUpdateFile(t, a, "chapter.md", "same edit")
	writeUpdateFile(t, b, "chapter.md", "same edit")
	runSyncTest(t, "send", b)
	result, _, err := readStatus(t, a)
	if err != nil || !result.Remote.Advanced || result.Remote.MatchesLocal == nil || !*result.Remote.MatchesLocal || len(result.Conflicts) > 0 {
		t.Fatal(result, err)
	}
	if !strings.Contains(result.Next, "files match") || strings.Contains(result.Next, "upload") {
		t.Fatal(result.Next)
	}
}

func TestStatusDeadlineAlsoBoundsSessionLockWait(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	unlock, err := lockSession()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	unexpected, err := lockSessionContext(ctx)
	if unexpected != nil {
		unexpected()
	}
	unlock()
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("session lock ignored timeout: %v", err)
	}
	// A cancelled waiter must release its descriptor without keeping the lock.
	next, err := lockSessionContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	next()
}
