//go:build !cgo

package store

// IsUniqueConstraint is false in client-only builds: the non-CGO SQLite
// driver cannot open a database and never returns constraint errors.
func IsUniqueConstraint(err error) bool { return false }
