package fileproject

import (
	"context"
	"github.com/InkyQuill/open-edda/project"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func indexFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".edda"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".edda", "checkout.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}
func hashIndexed(t *testing.T, index *DigestIndex, root string) (string, bool) {
	t.Helper()
	f, err := os.Open(filepath.Join(root, "file"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	digest, _, hit, err := index.Hash(context.Background(), "file", f)
	if err != nil {
		t.Fatal(err)
	}
	offset, err := f.Seek(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if hit && offset != 0 {
		t.Fatal("cache hit still read file contents")
	}
	index.Save()
	return digest, hit
}
func TestDigestIndexReusesUnchangedAndDetectsRestoredMtime(t *testing.T) {
	root := indexFixture(t)
	initial := OpenDigestIndex(root)
	initial.started = time.Now().Add(2 * time.Second)
	first, hit := hashIndexed(t, initial, root)
	if hit {
		t.Fatal("cold hit")
	}
	index := OpenDigestIndex(root)
	// Advance the test scan boundary without sleeping. The separate racy test
	// exercises the actual current-second rule.
	index.started = time.Now().Add(2 * time.Second)
	second, hit := hashIndexed(t, index, root)
	if !hit || second != first {
		t.Fatal("unchanged bytes not cached")
	}
	info, err := os.Stat(filepath.Join(root, "file"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("edited"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, "file"), info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	index = OpenDigestIndex(root)
	index.started = time.Now().Add(2 * time.Second)
	changed, hit := hashIndexed(t, index, root)
	if hit || changed == first {
		t.Fatal("same size restored-mtime edit hidden")
	}
	// Atomic replacement, even with the same content, must check its new inode.
	if err := os.WriteFile(filepath.Join(root, "replacement"), []byte("edited"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "replacement"), filepath.Join(root, "file")); err != nil {
		t.Fatal(err)
	}
	index = OpenDigestIndex(root)
	index.started = time.Now().Add(2 * time.Second)
	_, hit = hashIndexed(t, index, root)
	if hit {
		t.Fatal("replacement trusted old inode")
	}
}
func TestDigestIndexRacyAndCorruptCacheFallBack(t *testing.T) {
	root := indexFixture(t)
	hashIndexed(t, OpenDigestIndex(root), root)
	index := OpenDigestIndex(root)
	record := index.Files["file"]
	index.started = time.Unix(record.Stamp.Changed.Sec, 0)
	if _, hit := hashIndexed(t, index, root); hit {
		t.Fatal("racily clean file was not read")
	}
	// A future scan must not trust a record first hashed in the same timestamp
	// second, even if a coarse filesystem could report identical stat values.
	index = OpenDigestIndex(root)
	index.started = time.Now().Add(2 * time.Second)
	if _, hit := hashIndexed(t, index, root); hit {
		t.Fatal("old racy entry became clean without rehashing")
	}

	if err := os.WriteFile(filepath.Join(root, ".edda", "index.json"), []byte("truncated"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, hit := hashIndexed(t, OpenDigestIndex(root), root); hit {
		t.Fatal("trusted corrupt cache")
	}
}
func TestInventoryIndexStillDiscoversAddsDeletesAndIgnoreChanges(t *testing.T) {
	root := indexFixture(t)
	if _, err := ScanInventory(context.Background(), root, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "file")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "new.md"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	inv, err := ScanInventory(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Entries) != 1 || inv.Entries[0].Path != "new.md" {
		t.Fatalf("stale inventory: %+v", inv.Entries)
	}
	if err := os.WriteFile(filepath.Join(root, ".eddaignore"), []byte("new.md\n"), 0600); err != nil {
		t.Fatal(err)
	}
	inv, err = ScanInventory(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range inv.Entries {
		if e.Path == "new.md" {
			t.Fatal("cached file bypassed new ignore rule")
		}
	}
	inv, err = ScanInventory(context.Background(), root, nil, []project.TreeEntry{{Path: "new.md"}})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range inv.Entries {
		if e.Path == "new.md" {
			found = true
		}
	}
	if !found {
		t.Fatal("tracked file incorrectly ignored")
	}
}

func BenchmarkDigestIndex(b *testing.B) {
	root := b.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".edda"), 0700); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".edda", "checkout.json"), []byte(`{}`), 0600); err != nil {
		b.Fatal(err)
	}
	data := []byte(strings.Repeat("x", 4<<20))
	if err := os.WriteFile(filepath.Join(root, "file"), data, 0600); err != nil {
		b.Fatal(err)
	}
	for _, cached := range []bool{false, true} {
		name := "hash"
		if cached {
			name = "cached"
		}
		b.Run(name, func(b *testing.B) {
			index := OpenDigestIndex(root)
			index.started = time.Now().Add(time.Hour)
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if !cached {
					clear(index.Files)
				}
				f, err := os.Open(filepath.Join(root, "file"))
				if err != nil {
					b.Fatal(err)
				}
				_, _, _, err = index.Hash(context.Background(), "file", f)
				f.Close()
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
