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
	return fileStamp{uint64(s.Dev), s.Ino, s.Size, s.Mode, digestTime{s.Mtim.Sec, s.Mtim.Nsec}, digestTime{s.Ctim.Sec, s.Ctim.Nsec}}, true
}
