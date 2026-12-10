//go:build !linux && !darwin

package fileproject

import "os"

func stamp(info os.FileInfo) (fileStamp, bool) { return fileStamp{}, false }
