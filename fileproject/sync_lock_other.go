//go:build !unix

package fileproject

import "errors"

func lockSyncStateFile(root string) (func(), error) { return nil, errors.ErrUnsupported }
