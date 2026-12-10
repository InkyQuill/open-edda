package main

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

const canReuseCheckoutObjects = false

func openRootNoFollow(root *os.Root, name string) (*os.File, error) {
	return nil, errors.ErrUnsupported
}
func openExistingNoFollow(name string) (*os.File, error) {
	return nil, errors.ErrUnsupported
}
func openLockFile(name string) (*os.File, error) {
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_ALWAYS,
		windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil ||
		info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		windows.CloseHandle(handle)
		return nil, errors.New("lock must be a regular file, not a reparse point")
	}
	return os.NewFile(uintptr(handle), name), nil
}
func tryLock(file *os.File) error {
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}
func lockWouldBlock(err error) bool { return errors.Is(err, windows.ERROR_LOCK_VIOLATION) }
