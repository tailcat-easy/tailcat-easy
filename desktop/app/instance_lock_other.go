//go:build !unix && !windows

package app

func tryLockInstanceFile(string) (func(), bool, error) {
	return func() {}, true, nil
}
