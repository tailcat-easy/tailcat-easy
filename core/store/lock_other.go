//go:build !unix && !windows

package store

// lockFile is a no-op on platforms without advisory file locking; the
// in-process mutex still serializes writers within one process.
func lockFile(string) (func(), error) {
	return func() {}, nil
}
