//go:build cgo

package store

import (
	"errors"

	"github.com/mattn/go-sqlite3"
)

// IsUniqueConstraint reports whether SQLite rejected a duplicate value.
func IsUniqueConstraint(err error) bool {
	var sqliteErr sqlite3.Error
	return errors.As(err, &sqliteErr) && sqliteErr.ExtendedCode == sqlite3.ErrConstraintUnique
}
