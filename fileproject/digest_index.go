package fileproject

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// DigestIndex is a disposable stat cache, never an authority for overwriting
// files. Callers still verify staged bytes and moved originals before commit.
// It is scoped to a checkout's directory identity, not merely its pathname.
type DigestIndex struct {
	Schema    int                     `json:"schema"`
	Device    uint64                  `json:"device"`
	Inode     uint64                  `json:"inode"`
	Files     map[string]digestRecord `json:"files"`
	directory string
	started   time.Time
	dirty     bool
}
type fileStamp struct {
	Device   uint64
	Inode    uint64
	Size     int64
	Mode     uint32
	Modified syscall.Timespec
	Changed  syscall.Timespec
}
type digestRecord struct {
	Stamp    fileStamp
	Hash     string
	Observed int64
}

func stamp(info os.FileInfo) (fileStamp, bool) {
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileStamp{}, false
	}
	return fileStamp{uint64(s.Dev), s.Ino, s.Size, s.Mode, s.Mtim, s.Ctim}, true
}

// OpenDigestIndex only enables persistence for an existing real .edda binding.
// Missing/corrupt/unsupported indexes simply fall back to hashing.
func OpenDigestIndex(directory string) *DigestIndex {
	index := &DigestIndex{Schema: 1, Files: map[string]digestRecord{}, started: time.Now()}
	info, err := os.Stat(directory)
	if err != nil {
		return index
	}
	st, ok := stamp(info)
	if !ok {
		return index
	}
	index.Device, index.Inode = st.Device, st.Inode
	meta, err := os.Lstat(filepath.Join(directory, ".edda"))
	if err != nil || !meta.IsDir() || meta.Mode()&os.ModeSymlink != 0 {
		return index
	}
	binding, err := os.Lstat(filepath.Join(directory, ".edda", "checkout.json"))
	if err != nil || !binding.Mode().IsRegular() {
		return index
	}
	index.directory = filepath.Join(directory, ".edda")
	f, err := os.OpenFile(filepath.Join(index.directory, "index.json"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return index
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 16<<20 {
		return index
	}
	var stored DigestIndex
	if json.NewDecoder(io.LimitReader(f, 16<<20)).Decode(&stored) == nil && stored.Schema == 1 && stored.Device == index.Device && stored.Inode == index.Inode && len(stored.Files) <= 20000 && stored.Files != nil {
		index.Files = stored.Files
	}
	return index
}

// Hash uses nanosecond mtime AND ctime, inode, device, size and mode. Files in
// the current timestamp second are always read (Git's racily-clean safeguard,
// conservatively extended to second-resolution filesystems). Restored mtimes
// cannot hide edits because ctime also has to match.
func (index *DigestIndex) Hash(ctx context.Context, name string, file *os.File) (string, int64, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", 0, false, err
	}
	before, err := file.Stat()
	if err != nil {
		return "", 0, false, err
	}
	if !before.Mode().IsRegular() {
		return "", 0, false, fmt.Errorf("%q is not a regular file", name)
	}
	st, ok := stamp(before)
	if ok && index.directory != "" && st.Modified.Sec < index.started.Unix() && st.Changed.Sec < index.started.Unix() {
		if record, found := index.Files[name]; found && record.Stamp == st && st.Modified.Sec < record.Observed && st.Changed.Sec < record.Observed {
			decoded, err := hex.DecodeString(record.Hash)
			if err == nil && len(decoded) == sha256.Size {
				return record.Hash, before.Size(), true, nil
			}
		}
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(inventoryReader{ctx, file}, before.Size()+1))
	if err != nil {
		return "", 0, false, err
	}
	after, err := file.Stat()
	if err != nil {
		return "", 0, false, err
	}
	end, valid := stamp(after)
	if n != before.Size() || (ok && (!valid || st != end)) {
		return "", 0, false, fmt.Errorf("%q changed while hashing", name)
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if ok && index.directory != "" {
		index.Files[name] = digestRecord{Stamp: st, Hash: digest, Observed: index.started.Unix()}
		index.dirty = true
	}
	return digest, n, false, nil
}

// Save is best-effort: a cache failure must never prevent a safe sync. Atomic
// replacement permits concurrent read-only status commands; a lost cache entry
// only costs another hash. No durability fsync is needed for disposable data.
func (index *DigestIndex) Save() {
	if index.directory == "" || !index.dirty {
		return
	}
	if len(index.Files) > 20000 {
		return
	}
	f, err := os.CreateTemp(index.directory, "index-*")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(index)
	closeErr := f.Close()
	if err == nil && closeErr == nil {
		_ = os.Rename(f.Name(), filepath.Join(index.directory, "index.json"))
	}
}
