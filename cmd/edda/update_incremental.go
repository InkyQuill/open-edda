package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"

	"github.com/InkyQuill/open-edda/fileproject"
	"github.com/InkyQuill/open-edda/project"
	"golang.org/x/sys/unix"
)

// subsetVersion retains the ancestors required by ValidateTree, but only the
// requested file bytes. The full version manifest remains in the update plan.
func subsetVersion(v project.ProjectVersion, wanted func(project.TreeEntry) bool) project.ProjectVersion {
	keep := map[string]bool{}
	for _, e := range v.Entries {
		if wanted(e) {
			for n := e.Path; n != "."; n = path.Dir(n) {
				keep[n] = true
			}
		}
	}
	entries := []project.TreeEntry{}
	for _, e := range v.Entries {
		if keep[e.Path] {
			entries = append(entries, e)
		}
	}
	v.Entries = entries
	return v
}

func prepareIncremental(ctx context.Context, client *importClient, root, dir string, p updatePlan) error {
	localRoot, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer localRoot.Close()
	cache := objectReuse{Root: localRoot, Paths: map[string]string{}}
	for _, n := range p.Snapshot {
		if n.Kind == "file" {
			cache.Paths[n.Hash] = n.Path
		}
	}
	conflict := func(e project.TreeEntry) bool {
		for _, name := range p.Conflicts {
			if name == "." || e.Path == name || strings.HasPrefix(e.Path, name+"/") {
				return true
			}
		}
		return false
	}
	local := entryMap(p.Local.Entries)
	incoming := subsetVersion(p.Remote, func(e project.TreeEntry) bool { return conflict(e) || !equalEntry(e, local[e.Path]) })
	if err := prepareCheckout(ctx, client, incoming, filepath.Join(dir, "remote"), p.Before.Server, "Preparing incoming changes", cache); err != nil {
		return err
	}
	if len(p.Conflicts) == 0 {
		return nil
	}
	// Only conflicts need human-readable three-way copies. Originals of changed
	// paths will be renamed into backup/ before installation, not copied wholesale.
	base := subsetVersion(p.Before.Base, conflict)
	if err := prepareCheckout(ctx, client, base, filepath.Join(dir, "base"), p.Before.Server, "Preparing conflict base files", cache); err != nil {
		return err
	}
	localVersion := p.Before.Base
	localVersion.Entries = p.Local.Entries
	localVersion = subsetVersion(localVersion, conflict)
	return prepareCheckout(ctx, client, localVersion, filepath.Join(dir, "local"), p.Before.Server, "Preserving conflict local files", cache)
}

// plannedNodes overlays the selected portable entries on the real local tree.
// Excluded descendants are retained; replacing their parent is refused.
func plannedNodes(p updatePlan, sources map[string]string) ([]localNode, error) {
	local, remote := entryMap(p.Local.Entries), entryMap(p.Remote.Entries)
	nodes := map[string]localNode{}
	for _, n := range p.Snapshot {
		nodes[n.Path] = n
	}
	for name := range local {
		if _, keep := sources[name]; !keep {
			delete(nodes, name)
		}
	}
	for name, side := range sources {
		e := local[name]
		if side == "remote" {
			e = remote[name]
		}
		n, exists := nodes[name]
		if !exists || n.Kind != e.Kind {
			n = localNode{Path: name, Kind: e.Kind, Mode: 0600}
			if e.Kind == "directory" {
				n.Mode = 0700
			}
		}
		n.Hash = e.SHA256
		n.Link = ""
		nodes[name] = n
	}
	result := make([]localNode, 0, len(nodes))
	for name, n := range nodes {
		if parent := path.Dir(name); parent != "." && nodes[parent].Kind != "directory" {
			return nil, fmt.Errorf("cannot replace %q (local-only contents are preserved)", parent)
		}
		result = append(result, n)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	return result, nil
}

// Keep existing directories in place. A structural replacement is one unit;
// ordinary edits are individual files, never their unchanged siblings.
func incrementalUnits(before, after []localNode) []updateUnit {
	old, next := map[string]localNode{}, map[string]localNode{}
	names := map[string]bool{}
	for _, n := range before {
		old[n.Path] = n
		names[n.Path] = true
	}
	for _, n := range after {
		next[n.Path] = n
		names[n.Path] = true
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	units := []updateUnit{}
	covered := map[string]bool{}
	for _, name := range ordered {
		skip := false
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if covered[parent] {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		a, aok := old[name]
		b, bok := next[name]
		if a == b {
			continue
		}
		units = append(units, updateUnit{Name: name, Old: aok, New: bok, Phase: "pending"})
		covered[name] = true
	}
	return units
}

func buildIncrementalResult(ctx context.Context, root string, state checkout, p updatePlan, sources map[string]string) ([]localNode, []updateUnit, error) {
	after, err := plannedNodes(p, sources)
	if err != nil {
		return nil, nil, err
	}
	units := incrementalUnits(p.Snapshot, after)
	dir := filepath.Join(root, ".edda", state.Update)
	result := filepath.Join(dir, "result")
	if err := os.RemoveAll(result); err != nil {
		return nil, nil, err
	}
	if err := os.Mkdir(result, 0700); err != nil {
		return nil, nil, err
	}
	syncPhase(ctx, "Staging changed paths")
	quietChecks := fileproject.WithProgress(ctx, func(fileproject.Progress) {})
	for _, u := range units {
		for _, n := range nodesUnder(after, u.Name) {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			target := filepath.Join(result, n.Path)
			if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				return nil, nil, err
			}
			switch n.Kind {
			case "directory":
				if err := os.Mkdir(target, os.FileMode(n.Mode)); err != nil {
					return nil, nil, err
				}
			case "file":
				// Copy-on-write cloning keeps staged conflict evidence independent of
				// later author edits; the fallback copies only this changed file.
				if sources[n.Path] != "remote" {
					return nil, nil, errors.New("structural update requires an unstaged local file")
				}
				if err := cloneUpdateFile(ctx, filepath.Join(dir, "remote", n.Path), target, os.FileMode(n.Mode)); err != nil {
					return nil, nil, err
				}

			default:
				return nil, nil, fmt.Errorf("cannot stage local-only path %q", n.Path)
			}
		}
	}
	if err := syncTreeDirectories(result); err != nil {
		return nil, nil, err
	}
	// Verify actual staged bytes, including when resuming a conflict resolution.
	for _, u := range units {
		if !u.New {
			continue
		}
		got, err := localSnapshot(quietChecks, result, "", u.Name)
		if err != nil {
			return nil, nil, err
		}
		if !reflect.DeepEqual(got, nodesUnder(after, u.Name)) {
			return nil, nil, errors.New("incoming recovery files changed")
		}
	}
	return after, units, nil
}

func cloneUpdateFile(ctx context.Context, source, target string, mode os.FileMode) error {
	in, err := os.OpenFile(source, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("staged source is not a regular file")
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer out.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.IoctlFileClone(int(out.Fd()), int(in.Fd())); err != nil {
		if err := out.Truncate(0); err != nil {
			return err
		}
		if _, err := io.Copy(out, io.LimitReader(&updateReader{ctx: ctx, reader: in}, info.Size()+1)); err != nil {
			return err
		}
	}
	if err := out.Chmod(mode); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	return out.Close()
}
