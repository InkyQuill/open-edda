//go:build !unix

package main

import (
	"errors"
	"os"
)

func openReviewSnapshot(root, name string) (*os.File, error) { return nil, errors.ErrUnsupported }
