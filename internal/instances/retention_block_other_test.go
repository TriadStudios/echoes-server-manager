//go:build !windows

package instances

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/TriadStudios/echoes-server-manager/internal/store"
)

// blockDelete keeps rel from being deleted until the returned function is
// called: its folder loses its write permission. The superuser deletes
// regardless, so the test is skipped for it.
func blockDelete(t *testing.T, st *store.Store, rel string) (unblock func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the superuser deletes from a folder without write permission")
	}
	abs, err := st.Abs(rel)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(abs)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	unblock = func() { os.Chmod(dir, 0o700) }
	t.Cleanup(unblock)
	return unblock
}
