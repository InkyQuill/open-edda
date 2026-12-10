package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/InkyQuill/open-edda/fileproject"
	"github.com/InkyQuill/open-edda/project"
)

const reviewMaxBytes = 2 << 20

type reviewVersion struct {
	Kind   string `json:"kind"`
	Text   string `json:"text"`
	SHA256 string `json:"sha256,omitempty"`
	Reason string `json:"reason,omitempty"`
}
type reviewRecord struct {
	Path     string                   `json:"path"`
	Pair     string                   `json:"pair"`
	Choice   *string                  `json:"choice"`
	Versions map[string]reviewVersion `json:"versions"`
}
type reviewResponse struct {
	SchemaVersion int            `json:"schema_version"`
	Revision      string         `json:"revision"`
	Phase         string         `json:"phase"`
	Conflicts     []reviewRecord `json:"conflicts"`
}

func pairKey(name string) string {
	if strings.HasSuffix(name, ".md.review.json") {
		return strings.TrimSuffix(name, ".review.json")
	}
	if strings.HasSuffix(name, ".review.json") {
		return strings.TrimSuffix(name, ".review.json") + ".md"
	}
	return name
}
func reviewPaths(p updatePlan) []string {
	maps := []map[string]project.TreeEntry{entryMap(p.Before.Base.Entries), entryMap(p.Local.Entries), entryMap(p.Remote.Entries)}
	all, selected := map[string]bool{}, map[string]bool{}
	for _, m := range maps {
		for n := range m {
			all[n] = true
		}
	}
	for n := range all {
		if !equalEntry(maps[0][n], maps[1][n]) || !equalEntry(maps[0][n], maps[2][n]) {
			selected[n] = true
		}
	}
	groups := map[string]bool{}
	for n := range selected {
		groups[pairKey(n)] = true
	}
	for n := range all {
		if groups[pairKey(n)] {
			selected[n] = true
		}
	}
	result := make([]string, 0, len(selected))
	for n := range selected {
		result = append(result, n)
	}
	sort.Strings(result)
	return result
}
func writeNoReview(out io.Writer) error {
	return json.NewEncoder(out).Encode(reviewResponse{SchemaVersion: 1, Phase: "none", Conflicts: []reviewRecord{}})
}
func inspectReview(root string, out io.Writer) error {
	unlock, err := lockCheckout(root)
	if err != nil {
		return err
	}
	defer unlock()
	state, err := readCheckout(root)
	if err != nil {
		return err
	}
	if state.Update == "" {
		return writeNoReview(out)
	}
	p, err := loadUpdate(root, state)
	if err != nil {
		return err
	}
	return writeReview(root, state, p, out)
}
func writeReview(root string, state checkout, p updatePlan, out io.Writer) error {
	r, err := makeReview(root, state, p)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(r)
}
func makeReview(root string, state checkout, p updatePlan) (reviewResponse, error) {
	r := reviewResponse{SchemaVersion: 1, Phase: p.Phase, Conflicts: []reviewRecord{}}
	if p.Phase != "ready" {
		return r, nil
	}
	live, err := localSnapshot(context.Background(), root, "", "*")
	if err != nil {
		return r, errors.New("cannot verify working tree")
	}
	if !reflect.DeepEqual(live, p.Snapshot) {
		return r, errors.New("stale review: working tree changed")
	}
	maps := map[string]map[string]project.TreeEntry{"base": entryMap(p.Before.Base.Entries), "local": entryMap(p.Local.Entries), "remote": entryMap(p.Remote.Entries)}
	names := p.Conflicts
	if p.ReviewOnly {
		names = p.Conflicts
	}
	if len(names) > 10000 {
		return r, errors.New("review exceeds path limit")
	}
	previewBytes := 0
	for _, n := range names {
		rec := reviewRecord{Path: n, Pair: pairKey(n), Versions: map[string]reviewVersion{}}
		if n == "." {
			for _, side := range []string{"base", "local", "remote"} {
				rec.Versions[side] = reviewVersion{Kind: "unsupported", Reason: "structural"}
			}
			r.Conflicts = append(r.Conflicts, rec)
			continue
		}
		if c := p.Choices[n]; c != "" {
			cc := c
			rec.Choice = &cc
		}
		for _, side := range []string{"base", "local", "remote"} {
			e, ok := maps[side][n]
			if !ok {
				rec.Versions[side] = reviewVersion{Kind: "absent"}
				continue
			}
			if n == "." || e.Kind != "file" || !validUpdatePath(n) {
				rec.Versions[side] = reviewVersion{Kind: "unsupported", Reason: "structural"}
				continue
			}
			data, digest, readErr := readReviewFile(filepath.Join(root, ".edda", state.Update, side), n, e.Bytes)
			if readErr != nil {
				return r, errors.New("review snapshot missing or changed")
			}
			if digest != e.SHA256 {
				return r, errors.New("review snapshot missing or changed")
			}
			if e.Bytes > reviewMaxBytes {
				rec.Versions[side] = reviewVersion{Kind: "unsupported", Reason: "oversize", SHA256: digest}
				continue
			}
			if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
				rec.Versions[side] = reviewVersion{Kind: "unsupported", Reason: "binary", SHA256: digest}
			} else {
				rec.Versions[side] = reviewVersion{Kind: "file", Text: string(data), SHA256: digest}
			}
		}
		encoded, encodeErr := json.Marshal(rec)
		if encodeErr != nil {
			return r, encodeErr
		}
		previewBytes += len(encoded)
		if previewBytes > 8<<20 {
			return r, errors.New("review exceeds preview size limit")
		}
		r.Conflicts = append(r.Conflicts, rec)
	}
	hash := sha256.New()
	err = json.NewEncoder(hash).Encode(struct {
		State   checkout
		Plan    updatePlan
		Live    []localNode
		Records []reviewRecord
	}{state, p, live, r.Conflicts})
	if err != nil {
		return r, err
	}
	r.Revision = hex.EncodeToString(hash.Sum(nil))
	return r, nil
}
func readReviewFile(root, name string, size int64) ([]byte, string, error) {
	if size < 0 || size > 128<<20 {
		return nil, "", errors.New("snapshot exceeds verification limit")
	}
	dir, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", err
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
		if i < len(parts)-1 {
			flags |= unix.O_DIRECTORY
		}
		next, e := unix.Openat(dir, part, flags, 0)
		unix.Close(dir)
		if e != nil {
			return nil, "", e
		}
		dir = next
	}
	f := os.NewFile(uintptr(dir), "snapshot")
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, "", errors.New("invalid snapshot")
	}
	hash := sha256.New()
	var data []byte
	if size <= reviewMaxBytes {
		data, err = io.ReadAll(io.LimitReader(f, size+1))
		if err == nil {
			_, err = hash.Write(data)
		}
		if int64(len(data)) != size {
			return nil, "", errors.New("invalid snapshot")
		}
	} else {
		var n int64
		n, err = io.Copy(hash, io.LimitReader(f, size+1))
		if n != size {
			return nil, "", errors.New("invalid snapshot")
		}
	}
	if err != nil {
		return nil, "", err
	}
	return data, hex.EncodeToString(hash.Sum(nil)), nil
}

func resolveReview(root, expected, filename string, out io.Writer) error {
	f, err := os.OpenFile(filename, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return errors.New("cannot read choices")
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return errors.New("invalid choices file")
	}
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return errors.New("cannot read choices")
	}
	if len(data) > 1<<20 {
		return errors.New("choices exceed limit")
	}
	choices := map[string]string{}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return errors.New("invalid choices")
	}
	for dec.More() {
		token, err = dec.Token()
		if err != nil {
			return errors.New("invalid choices")
		}
		key, ok := token.(string)
		if !ok {
			return errors.New("invalid choices")
		}
		if _, exists := choices[key]; exists {
			return errors.New("duplicate choice")
		}
		var value string
		if dec.Decode(&value) != nil {
			return errors.New("invalid choices")
		}
		choices[key] = value
	}
	if _, err = dec.Token(); err != nil {
		return errors.New("invalid choices")
	}
	if _, err = dec.Token(); err != io.EOF {
		return errors.New("invalid choices")
	}

	unlock, err := lockCheckout(root)
	if err != nil {
		return err
	}
	defer unlock()
	state, err := readCheckout(root)
	if err != nil {
		return err
	}
	p, err := loadUpdate(root, state)
	if err != nil {
		return err
	}
	if p.Phase != "ready" || !p.ReviewOnly {
		return errors.New("prepared review required")
	}
	r, err := makeReview(root, state, p)
	if err != nil {
		return err
	}
	if r.Revision != expected {
		return errors.New("stale review revision")
	}
	if len(choices) != len(r.Conflicts) {
		return errors.New("choices must cover all reviewed paths")
	}
	groups := map[string]string{}
	for _, rec := range r.Conflicts {
		c := choices[rec.Path]
		if c != "local" && c != "remote" {
			return errors.New("invalid or missing choice")
		}
		if old := groups[rec.Pair]; old != "" && old != c {
			return errors.New("paired paths require same side")
		}
		groups[rec.Pair] = c
		for _, v := range rec.Versions {
			if v.Kind == "unsupported" {
				return errors.New("unsupported review item")
			}
		}
	}
	for n := range choices {
		if !validUpdatePath(n) || path.Clean(n) != n {
			return errors.New("invalid choice path")
		}
	}
	p.Choices = choices
	if _, conflicts, err := mergeSelection(p); err != nil || len(conflicts) > 0 {
		return errors.New("chosen tree is structurally unsupported")
	}
	if err = saveUpdate(root, state, p); err != nil {
		return err
	}
	if err = applyUpdate(context.Background(), root, state, p); err != nil {
		return fmt.Errorf("update stopped; inspect recovery state: %w", err)
	}
	return json.NewEncoder(out).Encode(map[string]any{"schema_version": 1, "phase": "applied"})
}

// refreshReview creates a new pinned review while leaving the previous plan and
// its evidence intact. Only the checkout reference is published after all
// preparation and freshness checks succeed.
func refreshReview(ctx context.Context, root string, state checkout, old updatePlan) (checkout, updatePlan, error) {
	before := state
	before.Update = ""
	c, err := resolveConnection(state.Server)
	if err != nil {
		return state, old, err
	}
	client, err := newImportClient(c.Server, state.Base.ProjectID, c.Token)
	if err != nil {
		return state, old, err
	}
	inventory, err := fileproject.ScanInventory(ctx, root, state.localExclusions(), state.Base.Entries, state.Identity)
	if err != nil {
		return state, old, err
	}
	if len(inventory.Problems) > 0 {
		return state, old, errors.New("working tree cannot be prepared for review")
	}
	snapshot, err := localSnapshot(ctx, root, "", "*")
	if err != nil {
		return state, old, err
	}
	p := updatePlan{Incremental: true, ReviewOnly: true, Before: before, Remote: old.Remote, Local: inventory, Snapshot: snapshot, Choices: map[string]string{}, Phase: "ready"}
	p.Local.Entries = localIdentities(before, inventory.Entries)
	_, conflicts, err := mergeSelection(p)
	if err != nil {
		return state, old, err
	}
	p.Conflicts = reviewPaths(p)
	if len(conflicts) == 1 && conflicts[0] == "." {
		p.Conflicts = append(p.Conflicts, ".")
	}
	dir, err := os.MkdirTemp(filepath.Join(root, ".edda"), "update-")
	if err != nil {
		return state, old, err
	}
	published := false
	defer func() {
		if !published {
			os.RemoveAll(dir)
		}
	}()
	for _, name := range []string{"local", "remote", "base"} {
		if err = os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
			return state, old, err
		}
	}
	if err = prepareIncremental(ctx, client, root, dir, p); err != nil {
		return state, old, err
	}
	verifyInventory, err := fileproject.ScanInventory(ctx, root, state.localExclusions(), state.Base.Entries, state.Identity)
	if err != nil || !reflect.DeepEqual(inventory, verifyInventory) {
		return state, old, errors.New("working inventory changed while preparing review")
	}
	verify, err := localSnapshot(ctx, root, "", "*")
	if err != nil {
		return state, old, err
	}
	if !reflect.DeepEqual(snapshot, verify) {
		return state, old, errors.New("working tree changed while preparing review")
	}
	next := state
	next.Update = filepath.Base(dir)
	if err = saveUpdate(root, next, p); err != nil {
		return state, old, err
	}
	published = true
	if err = writePrivateJSON(checkoutPath(root), next); err != nil {
		return state, old, err
	}
	return next, p, nil
}
