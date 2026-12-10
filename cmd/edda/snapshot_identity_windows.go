package main

import (
	"os"

	"golang.org/x/sys/windows"
)

func snapshotWorkingDirectoryIdentity() (device, fileID uint64, err error) {
	dir, err := os.Open(".")
	if err != nil {
		return 0, 0, err
	}
	defer dir.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(dir.Fd()), &info); err != nil {
		return 0, 0, err
	}
	return uint64(info.VolumeSerialNumber), uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow), nil
}
