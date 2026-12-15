package store

import (
	"io/fs"
	"os"
	"syscall"
)

// unlinkFile removes the entry name of r with unlinkat on a handle of r's
// directory and without AT_REMOVEDIR, so a directory is never removed
// (EISDIR). A link is removed itself.
func unlinkFile(r *os.Root, name string) error {
	d, err := r.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	if err := syscall.Unlinkat(int(d.Fd()), name); err != nil {
		return &fs.PathError{Op: "unlinkat", Path: name, Err: err}
	}
	return nil
}
