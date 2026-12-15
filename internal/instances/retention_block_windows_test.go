package instances

import (
	"syscall"
	"testing"

	"github.com/TriadStudios/echoes-server-manager/internal/store"
)

// blockDelete keeps rel from being deleted until the returned function is
// called: it holds the file open without letting others delete it.
func blockDelete(t *testing.T, st *store.Store, rel string) (unblock func()) {
	t.Helper()
	abs, err := st.Abs(rel)
	if err != nil {
		t.Fatal(err)
	}
	p, err := syscall.UTF16PtrFromString(abs)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	unblock = func() {
		if !closed {
			closed = true
			syscall.CloseHandle(h)
		}
	}
	t.Cleanup(unblock)
	return unblock
}
