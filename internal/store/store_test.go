package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "root"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestWriteReadJSON(t *testing.T) {
	s := open(t)
	type doc struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	if err := s.WriteJSON("instances/alpha/instance.json", doc{"alpha", 3}, 0o600); err != nil {
		t.Fatal(err)
	}
	var got doc
	if err := s.ReadJSON("instances/alpha/instance.json", &got); err != nil {
		t.Fatal(err)
	}
	if got != (doc{"alpha", 3}) {
		t.Fatalf("got %+v", got)
	}
	// overwrite
	if err := s.WriteJSON("instances/alpha/instance.json", doc{"alpha", 4}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadJSON("instances/alpha/instance.json", &got); err != nil || got.Count != 4 {
		t.Fatalf("after overwrite: %+v %v", got, err)
	}
	// no temp files left behind
	entries, err := s.ReadDir("instances/alpha")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "instance.json" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("unexpected files: %v", names)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(s.Path(), "instances", "alpha", "instance.json"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
		}
	}
}

func TestReadJSONMissingAndUnknownFields(t *testing.T) {
	s := open(t)
	var v struct{ A int }
	if err := s.ReadJSON("nope.json", &v); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("want ErrNotExist, got %v", err)
	}
	if err := s.WriteFile("x.json", []byte(`{"A":1,"B":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadJSON("x.json", &v); err == nil {
		t.Fatal("unknown field was accepted")
	}
}

func TestPathsOutsideRootRefused(t *testing.T) {
	s := open(t)
	bad := []string{"../x", "a/../../x", "/etc/passwd", `C:\x`, `a\..\..\x`, "a/\x00b"}
	for _, p := range bad {
		if err := s.WriteFile(p, []byte("x"), 0o600); err == nil {
			t.Errorf("write %q accepted", p)
		}
		if _, err := s.ReadFile(p); err == nil {
			t.Errorf("read %q accepted", p)
		}
		if _, err := s.Abs(p); err == nil {
			t.Errorf("Abs %q accepted", p)
		}
	}
	if err := s.RemoveAll("."); err == nil {
		t.Error("RemoveAll of root accepted")
	}
	if _, err := s.Rel(filepath.Dir(s.Path())); err == nil {
		t.Error("Rel of a path outside the root accepted")
	}
}

func TestSymlinkEscapeRefused(t *testing.T) {
	s := open(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(s.Path(), "link")); err != nil {
		t.Skipf("cannot create symlink here: %v", err)
	}
	if err := s.WriteFile("link/evil.txt", []byte("x"), 0o600); err == nil {
		t.Fatal("write through a symlink leaving the root was accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.txt")); err == nil {
		t.Fatal("file was written outside the root")
	}
	if _, err := s.OpenAppend("link/evil.log", 0o600); err == nil {
		t.Fatal("append through escaping symlink accepted")
	}
	// RemoveAll removes the link itself, never what it points to.
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveAll("link"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep.txt")); err != nil {
		t.Fatal("RemoveAll followed the symlink")
	}
}

func TestConcurrentWritersNeverTear(t *testing.T) {
	s := open(t)
	big := strings.Repeat("x", 64<<10)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 10 {
				v := map[string]string{"writer": fmt.Sprint(i, "-", j), "pad": big}
				if err := s.WriteJSON("state.json", v, 0o600); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 200 {
			b, err := s.ReadFile("state.json")
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				if runtime.GOOS == "windows" {
					continue // a reader may race the replace on Windows; content is what matters
				}
				t.Error(err)
				return
			}
			var v map[string]string
			if err := json.Unmarshal(b, &v); err != nil {
				t.Errorf("torn read: %v", err)
				return
			}
		}
	}()
	wg.Wait()
}

func TestLockSerialises(t *testing.T) {
	s := open(t)
	if err := s.WriteJSON("n.json", 0, 0o600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := s.Lock("n")
			defer unlock()
			var n int
			if err := s.ReadJSON("n.json", &n); err != nil {
				t.Error(err)
				return
			}
			if err := s.WriteJSON("n.json", n+1, 0o600); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var n int
	if err := s.ReadJSON("n.json", &n); err != nil || n != 20 {
		t.Fatalf("n=%d err=%v, want 20", n, err)
	}
}

func TestAppendMkdirRemoveAll(t *testing.T) {
	s := open(t)
	f, err := s.OpenAppend("logs/a.log", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("one\n")
	f.Close()
	f, _ = s.OpenAppend("logs/a.log", 0o600)
	f.WriteString("two\n")
	f.Close()
	b, err := s.ReadFile("logs/a.log")
	if err != nil || string(b) != "one\ntwo\n" {
		t.Fatalf("got %q %v", b, err)
	}
	if err := s.MkdirAll("builds/v1/bin", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteFile("builds/v1/bin/x", []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveAll("builds/v1"); err != nil {
		t.Fatal(err)
	}
	if s.Exists("builds/v1") {
		t.Fatal("builds/v1 still exists")
	}
	if err := s.RemoveAll("builds/missing"); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteFile("plain", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.MkdirAll("plain/sub", 0o700); err == nil {
		t.Fatal("MkdirAll through a file accepted")
	}
}

func TestCreateAndRename(t *testing.T) {
	s := open(t)
	f, err := s.Create("tmp/x1/bin/tool", 0o500)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("tool"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := s.Create("tmp/x1/bin/tool", 0o600); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second create: %v, want exists", err)
	}
	if err := s.Rename("tmp/x1", "builds/v1"); err != nil {
		t.Fatal(err)
	}
	if b, err := s.ReadFile("builds/v1/bin/tool"); err != nil || string(b) != "tool" {
		t.Fatalf("after rename: %q %v", b, err)
	}
	if s.Exists("tmp/x1") {
		t.Fatal("source still exists")
	}
	if err := s.MkdirAll("builds/v2", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteFile("tmp/y", []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Rename("tmp/y", "builds/v2"); err == nil {
		t.Fatal("rename over a directory accepted")
	}
	if err := s.Rename("tmp/y", "../outside"); err == nil {
		t.Fatal("rename outside the root accepted")
	}
	if err := s.WriteFile("tmp/z", []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteFile("data/z", []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Rename("tmp/z", "data/z"); err != nil {
		t.Fatal(err)
	}
	if b, _ := s.ReadFile("data/z"); string(b) != "new" {
		t.Fatalf("replace: %q", b)
	}
	if err := s.RemoveAll("builds/v1"); err != nil {
		t.Fatal(err)
	}
}

// OpenDir opens a real directory inside the root as a root of its own, and
// refuses one that is a link (or has a link on the way to it, even one
// that stays inside the root), a file on the way, a missing one, and a
// path that leaves the root. What is done through the opened root stays
// inside it.
func TestOpenDir(t *testing.T) {
	s := open(t)
	if err := s.WriteFile("a/b/c/f.log", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := s.OpenDir("a/b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Stat("c/f.log"); err != nil {
		t.Errorf("a file in the opened folder: %v", err)
	}
	if _, err := r.Stat("../b/c/f.log"); err == nil {
		t.Error("the opened folder reaches its parent")
	}
	r.Close()
	if _, err := s.OpenDir("a/missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing folder: %v", err)
	}
	if _, err := s.OpenDir("a/b/c/f.log/x"); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a file on the way: %v", err)
	}
	if _, err := s.OpenDir("a/b/c/f.log"); !errors.Is(err, ErrNotPlainDir) {
		t.Errorf("a file: %v", err)
	}
	for _, bad := range []string{"..", "../x", "/etc", `a\b`} {
		if r, err := s.OpenDir(bad); err == nil {
			r.Close()
			t.Errorf("%q was opened", bad)
		}
	}
	if err := os.Symlink("b", filepath.Join(s.Path(), "a", "inside")); err != nil {
		t.Skipf("cannot create symlink here: %v", err)
	}
	for _, rel := range []string{"a/inside", "a/inside/c"} {
		if r, err := s.OpenDir(rel); !errors.Is(err, ErrNotPlainDir) {
			if err == nil {
				r.Close()
			}
			t.Errorf("%s, through a link inside the root: %v", rel, err)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(s.Path(), "out")); err != nil {
		t.Fatal(err)
	}
	if r, err := s.OpenDir("out"); !errors.Is(err, ErrNotPlainDir) {
		if err == nil {
			r.Close()
		}
		t.Errorf("a link out of the root: %v", err)
	}
}

// hook sets one of the test hooks for the length of the test.
func hook(t *testing.T, h *func(string), f func(string)) {
	t.Helper()
	*h = f
	t.Cleanup(func() { *h = nil })
}

// rename moves rel to to inside the store's root by path, for a test.
func (s *Store) testRename(t *testing.T, rel, to string) {
	t.Helper()
	if err := os.Rename(filepath.Join(s.Path(), filepath.FromSlash(rel)), filepath.Join(s.Path(), filepath.FromSlash(to))); err != nil {
		t.Fatal(err)
	}
}

// A directory swapped for another one, or for a link (which os.Root
// follows while it stays inside the root), between the check and the
// opening is refused: OpenDir and OpenSubdir open only the directory they
// checked.
func TestOpenDirRefusesASwap(t *testing.T) {
	s := open(t)
	for _, rel := range []string{"logs/old.log", "backups/save.json"} {
		if err := s.WriteFile(rel, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if r, err := s.OpenDir("logs"); err != nil {
		t.Fatal(err)
	} else {
		r.Close()
	}

	// Another directory put in its place.
	hook(t, &testHookBeforeOpen, func(string) {
		testHookBeforeOpen = nil
		s.testRename(t, "logs", "logs.moved")
		s.testRename(t, "backups", "logs")
	})
	if r, err := s.OpenDir("logs"); !errors.Is(err, ErrNotPlainDir) {
		if err == nil {
			r.Close()
		}
		t.Fatalf("a directory swapped for another one: %v", err)
	}
	s.testRename(t, "logs", "backups")
	s.testRename(t, "logs.moved", "logs")

	// The same one level down, through OpenSubdir.
	if err := s.WriteFile("logs/Chat/chat.log", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.MkdirAll("logs/Other", 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := s.OpenDir("logs")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	chat, err := r.Lstat("Chat")
	if err != nil {
		t.Fatal(err)
	}
	if sub, err := OpenSubdir(r, "Chat", chat); err != nil {
		t.Fatal(err)
	} else {
		sub.Close()
	}
	hook(t, &testHookBeforeOpen, func(string) {
		testHookBeforeOpen = nil
		s.testRename(t, "logs/Chat", "logs/Chat.moved")
		s.testRename(t, "logs/Other", "logs/Chat")
	})
	if sub, err := OpenSubdir(r, "Chat", chat); !errors.Is(err, ErrNotPlainDir) {
		if err == nil {
			sub.Close()
		}
		t.Fatalf("a subdirectory swapped for another one: %v", err)
	}
	if err := s.WriteFile("logs/file.log", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if file, err := r.Lstat("file.log"); err != nil {
		t.Fatal(err)
	} else if sub, err := OpenSubdir(r, "file.log", file); !errors.Is(err, ErrNotPlainDir) {
		if err == nil {
			sub.Close()
		}
		t.Fatalf("a file as a subdirectory: %v", err)
	}
	// A name of more than one element is refused: OpenSubdir resolves one
	// element on the handle it is given, nothing more.
	if moved, err := r.Lstat("Chat.moved"); err != nil {
		t.Fatal(err)
	} else {
		for _, bad := range []string{"", ".", "..", "Chat.moved/", "x/Chat.moved", `x\Chat.moved`} {
			if sub, err := OpenSubdir(r, bad, moved); err == nil {
				sub.Close()
				t.Errorf("OpenSubdir(%q) opened a folder", bad)
			}
		}
	}

	// A link that stays inside the root put in its place.
	hook(t, &testHookBeforeOpen, func(string) {
		testHookBeforeOpen = nil
		s.testRename(t, "logs", "logs.moved")
		if err := os.Symlink("backups", filepath.Join(s.Path(), "logs")); err != nil {
			s.testRename(t, "logs.moved", "logs")
			t.Skipf("cannot create symlink here: %v", err)
		}
	})
	if r, err := s.OpenDir("logs"); !errors.Is(err, ErrNotPlainDir) {
		if err == nil {
			r.Close()
		}
		t.Fatalf("a directory swapped for a link inside the root: %v", err)
	}
}

// symlinks skips the test where symbolic links cannot be made (Windows
// without the right to make them).
func symlinks(t *testing.T) {
	t.Helper()
	if err := os.Symlink("x", filepath.Join(t.TempDir(), "link")); err != nil {
		t.Skipf("cannot create symlink here: %v", err)
	}
}

// OpenDir walks a path one level at a time, each on a handle of the level
// before it, and never resolves more than one element. An ancestor of the
// folder (instances/a of instances/a/logs) swapped for a link (to
// ../backups, or to the next instance folder, both inside the root, which
// os.Root follows) or for another folder (backups/ moved there) is refused
// when the swap comes before that level is opened: at the look (a link),
// by os.Root itself (a link that leaves the folder held), or by the
// comparison of the folder opened with the one looked at. A swap once the
// level is open changes nothing: the walk goes on in the folder it holds.
// Either way the other folder's logs are not opened. The one link that
// gets through is one back to the very folder looked at (moved aside): it
// opens that folder. (A walk that Lstats
// the joined path from the root at every level, then opens the whole path
// and compares it with the last Lstat, opens backups/logs when the swap
// comes once the ancestor was looked at.)
func TestOpenDirWalkHoldsEachLevel(t *testing.T) {
	cases := []struct {
		name string
		// other is the folder (root-relative) that takes the place of
		// instances/a: through a link with the text link, or moved there
		// when link is "".
		other, link string
		hook        *func(string)
		// at is the path the hook swaps instances/a at.
		at string
		// refused is the error OpenDir must answer; nil for any error,
		// and none at all when opens is set: the folder it walked to.
		refused error
		opens   bool
	}{
		{"link before the ancestor is looked at", "backups", "../backups", &testHookInWalk, "instances", ErrNotPlainDir, false},
		{"link out of the level between the look and the opening", "backups", "../backups", &testHookBeforeOpen, "instances/a", nil, false},
		{"link in the level between the look and the opening", "instances/b", "b", &testHookBeforeOpen, "instances/a", ErrNotPlainDir, false},
		{"link once the ancestor is open", "backups", "../backups", &testHookInWalk, "instances/a", nil, true},
		{"folder between the look and the opening", "backups", "", &testHookBeforeOpen, "instances/a", ErrNotPlainDir, false},
		{"folder once the ancestor is open", "backups", "", &testHookInWalk, "instances/a", nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.link != "" {
				symlinks(t)
			}
			s := open(t)
			for _, rel := range []string{"instances/a/logs/old.log", c.other + "/logs/precious.json"} {
				if err := s.WriteFile(rel, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			a := filepath.Join(s.Path(), "instances", "a")
			// Looked at through the root: on Windows a FileInfo of os.Stat
			// reads the file's id by its path only when it is compared,
			// and the path is gone by then.
			logs, err := s.Lstat("instances/a/logs")
			if err != nil {
				t.Fatal(err)
			}
			other, err := s.Lstat(c.other + "/logs")
			if err != nil {
				t.Fatal(err)
			}
			var fired bool
			var swapErr error
			hook(t, c.hook, func(at string) {
				if fired || at != c.at {
					return
				}
				fired = true
				if swapErr = os.Rename(a, a+".moved"); swapErr != nil {
					return
				}
				if c.link != "" {
					swapErr = os.Symlink(filepath.FromSlash(c.link), a)
				} else {
					swapErr = os.Rename(filepath.Join(s.Path(), filepath.FromSlash(c.other)), a)
				}
			})
			r, err := s.OpenDir("instances/a/logs")
			*c.hook = nil
			if r != nil {
				defer r.Close()
			}
			if swapErr != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("the swap cannot be made here (Windows does not rename a folder that is open): %v", swapErr)
				}
				t.Fatal(swapErr)
			}
			if !fired {
				t.Fatalf("the hook never ran at %s", c.at)
			}
			if now, err := os.Lstat(filepath.Join(a, "logs")); err != nil || !os.SameFile(now, other) {
				t.Fatalf("instances/a/logs is not %s/logs after the swap: %v", c.other, err)
			}
			if !c.opens {
				if err == nil || (c.refused != nil && !errors.Is(err, c.refused)) {
					t.Fatalf("OpenDir after the swap: %v, want %v", err, c.refused)
				}
				t.Logf("refused: %v", err)
				return
			}
			if err != nil {
				t.Fatalf("OpenDir of the folder it holds: %v", err)
			}
			got, err := r.Stat(".")
			if err != nil {
				t.Fatal(err)
			}
			if os.SameFile(got, other) {
				t.Fatalf("OpenDir(instances/a/logs) opened %s/logs", c.other)
			}
			if !os.SameFile(got, logs) {
				t.Fatalf("OpenDir(instances/a/logs) opened neither the logs folder it walked to nor %s/logs", c.other)
			}
			if _, err := r.Stat("old.log"); err != nil {
				t.Errorf("the log in the folder opened: %v", err)
			}
			if _, err := r.Stat("precious.json"); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the other folder's file through the folder opened: %v", err)
			}
		})
	}

	// A link put in place of instances/a between the look and the opening
	// that leads back to instances/a itself, moved aside, is followed by
	// os.Root and passes the comparison: it is the folder looked at.
	t.Run("link back to the folder looked at", func(t *testing.T) {
		symlinks(t)
		s := open(t)
		if err := s.WriteFile("instances/a/logs/old.log", []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		a := filepath.Join(s.Path(), "instances", "a")
		logs, err := s.Lstat("instances/a/logs")
		if err != nil {
			t.Fatal(err)
		}
		var fired bool
		var swapErr error
		hook(t, &testHookBeforeOpen, func(at string) {
			if fired || at != "instances/a" {
				return
			}
			fired = true
			if swapErr = os.Rename(a, a+".moved"); swapErr == nil {
				swapErr = os.Symlink("a.moved", a)
			}
		})
		r, err := s.OpenDir("instances/a/logs")
		testHookBeforeOpen = nil
		if r != nil {
			defer r.Close()
		}
		if swapErr != nil || !fired {
			t.Fatalf("the swap: ran %v, %v", fired, swapErr)
		}
		if fi, err := os.Lstat(a); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			t.Fatalf("instances/a is not a link after the swap: %v", err)
		}
		if err != nil {
			t.Fatalf("OpenDir through a link to the folder it looked at: %v", err)
		}
		if got, err := r.Stat("."); err != nil || !os.SameFile(got, logs) {
			t.Fatalf("OpenDir opened another folder than the one it looked at: %v", err)
		}
	})
}

// RemoveRegular removes only the regular file it was given: not one that
// has since been replaced by another file or a directory, and, on Linux,
// not a directory swapped in after its last look either.
func TestRemoveRegular(t *testing.T) {
	s := open(t)
	if err := s.MkdirAll("logs", 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := s.OpenDir("logs")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	write := func(name string) fs.FileInfo {
		t.Helper()
		if err := s.WriteFile("logs/"+name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		fi, err := r.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}

	fi := write("a.log")
	if err := RemoveRegular(r, "a.log", fi); err != nil || s.Exists("logs/a.log") {
		t.Fatalf("a plain removal: %v", err)
	}
	if err := RemoveRegular(r, "a.log", fi); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file: %v", err)
	}
	for _, bad := range []string{"", ".", "..", "x/a.log", `x\a.log`} {
		if err := RemoveRegular(r, bad, fi); err == nil || errors.Is(err, ErrChanged) {
			t.Errorf("name %q: %v", bad, err)
		}
	}

	// Replaced by another file, or by a directory, before the call.
	fi = write("b.log")
	if err := s.Remove("logs/b.log"); err != nil {
		t.Fatal(err)
	}
	write("b.log")
	if err := RemoveRegular(r, "b.log", fi); !errors.Is(err, ErrChanged) || !s.Exists("logs/b.log") {
		t.Fatalf("a file replaced by another: %v", err)
	}
	fi = write("c.log")
	if err := s.Remove("logs/c.log"); err != nil {
		t.Fatal(err)
	}
	if err := s.MkdirAll("logs/c.log", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRegular(r, "c.log", fi); !errors.Is(err, ErrChanged) || !s.Exists("logs/c.log") {
		t.Fatalf("a file replaced by a directory: %v", err)
	}
	dir, err := r.Lstat("c.log")
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveRegular(r, "c.log", dir); !errors.Is(err, ErrChanged) || !s.Exists("logs/c.log") {
		t.Fatalf("a directory: %v", err)
	}

	// Written to since it was looked at: the same file, a new size or a new
	// last change.
	fi = write("w.log")
	abs := filepath.Join(s.Path(), "logs", "w.log")
	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("more")); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.Chtimes(abs, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRegular(r, "w.log", fi); !errors.Is(err, ErrChanged) || !s.Exists("logs/w.log") {
		t.Fatalf("a file grown since it was looked at: %v", err)
	}
	fi, err = r.Lstat("w.log")
	if err != nil {
		t.Fatal(err)
	}
	later := fi.ModTime().Add(time.Second)
	if err := os.Chtimes(abs, later, later); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRegular(r, "w.log", fi); !errors.Is(err, ErrChanged) || !s.Exists("logs/w.log") {
		t.Fatalf("a file changed since it was looked at: %v", err)
	}
	if fi, err = r.Lstat("w.log"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRegular(r, "w.log", fi); err != nil || s.Exists("logs/w.log") {
		t.Fatalf("the same file looked at again: %v", err)
	}

	// Replaced by an empty directory after the last look.
	fi = write("d.log")
	hook(t, &testHookBeforeUnlink, func(name string) {
		if err := s.Remove("logs/" + name); err != nil {
			t.Fatal(err)
		}
		if err := s.MkdirAll("logs/"+name, 0o700); err != nil {
			t.Fatal(err)
		}
	})
	err = RemoveRegular(r, "d.log", fi)
	if runtime.GOOS == "linux" {
		if err == nil || !s.Exists("logs/d.log") {
			t.Fatalf("a directory swapped in after the last look was removed: %v", err)
		}
	} else {
		t.Logf("outside Linux a directory swapped in after the last look is removed (documented): %v, still there: %v", err, s.Exists("logs/d.log"))
	}

	// A link is not a regular file: never removed by it.
	testHookBeforeUnlink = nil
	if err := s.WriteFile("target.log", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "target.log"), filepath.Join(s.Path(), "logs", "e.log")); err != nil {
		t.Skipf("cannot create symlink here: %v", err)
	}
	link, err := r.Lstat("e.log")
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveRegular(r, "e.log", link); !errors.Is(err, ErrChanged) || !s.Exists("target.log") {
		t.Fatalf("a link: %v", err)
	}
	if _, err := r.Lstat("e.log"); err != nil {
		t.Fatalf("the link was removed: %v", err)
	}
}
