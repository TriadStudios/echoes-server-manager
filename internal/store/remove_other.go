//go:build !linux

package store

import "os"

// unlinkFile removes the entry name of r. os.Root has no call that removes
// only a file in the Go version ESM targets, so outside Linux (development
// systems) this is os.Root.Remove, which also removes an empty directory.
func unlinkFile(r *os.Root, name string) error {
	return r.Remove(name)
}
