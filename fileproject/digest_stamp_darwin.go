package fileproject

import (
	"os"
	"syscall"
)

func stamp(info os.FileInfo) (fileStamp, bool) {
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileStamp{}, false
	}
	return fileStamp{uint64(s.Dev), s.Ino, s.Size, uint32(s.Mode), digestTime{s.Mtimespec.Sec, s.Mtimespec.Nsec}, digestTime{s.Ctimespec.Sec, s.Ctimespec.Nsec}}, true
}
