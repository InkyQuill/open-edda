//go:build !linux

package main

import "errors"

func renameNoReplace(from, to string) error {
	return errors.New("confined update installation is supported only on Linux")
}

func renameNoReplaceChecked(from, to string, _ func(int, string) error) error {
	return renameNoReplace(from, to)
}

func (*moveSourceIdentity) checkAt(_ int, _ string) error {
	return errors.New("checking move file identity is supported only on Linux")
}

func (id *moveSourceIdentity) checkPath(_ string) error {
	return id.checkAt(0, "")
}
