package instances

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/config"
	"github.com/TriadStudios/echoes-server-manager/internal/fault"
	"github.com/TriadStudios/echoes-server-manager/internal/steamweb"
	"github.com/TriadStudios/echoes-server-manager/internal/store"
	"github.com/TriadStudios/echoes-server-manager/internal/testkit"
)

// blockingAccounts holds DeleteAccount until release is closed, so that a
// Delete holds its instance's lifecycle lock for as long as a test wants.
type blockingAccounts struct {
	SteamAccounts
	deleting, release chan struct{}
	once              sync.Once
}

func (b *blockingAccounts) DeleteAccount(ctx context.Context, id string) error {
	b.once.Do(func() { close(b.deleting) })
	<-b.release
	return b.SteamAccounts.DeleteAccount(ctx, id)
}

// A call that got an instance before a delete, and waited for its lock
// while the delete talked to Steam, finds it gone once the delete is done:
// Start launches no server, and no call puts the instance's folder back or
// leaves anything behind.
func TestCallsWaitingBehindADeleteFindItGone(t *testing.T) {
	s := testkit.NewSteamWeb(t, officialKey, officialApp)
	var block *blockingAccounts
	r := newRigWith(t, func(c *config.Config) { c.SteamAppID = "3694520" }, func(st *store.Store, cfg *config.Config) SteamAccounts {
		c, err := steamweb.NewClient(s.URL, s.Client)
		if err != nil {
			t.Fatal(err)
		}
		web := steamweb.New(steamweb.Options{Store: st, Config: cfg, API: c})
		if _, err := web.SetKey(context.Background(), officialKey); err != nil {
			t.Fatal(err)
		}
		block = &blockingAccounts{SteamAccounts: web, deleting: make(chan struct{}), release: make(chan struct{})}
		return block
	})
	r.install(testkit.BuildOptions{Version: "1.0"})
	r.install(testkit.BuildOptions{Version: "1.1"})
	ctx := context.Background()
	if _, err := r.m.Create(officialRequest("alpha")); err != nil {
		t.Fatal(err)
	}
	bk, err := r.m.Backup(ctx, "alpha", "")
	if err != nil {
		t.Fatal(err)
	}

	deleted := make(chan error, 1)
	go func() {
		_, err := r.m.Delete(ctx, "alpha", false)
		deleted <- err
	}()
	<-block.deleting // Delete holds alpha's lock, talking to Steam

	calls := map[string]func() error{
		"start": func() error { _, err := r.m.Start(ctx, "alpha", false); return err },
		"restart": func() error {
			_, err := r.m.Restart(ctx, "alpha", "", false)
			return err
		},
		"stop":    func() error { _, err := r.m.Stop(ctx, "alpha"); return err },
		"backup":  func() error { _, err := r.m.Backup(ctx, "alpha", ""); return err },
		"restore": func() error { _, err := r.m.Restore(ctx, "alpha", bk.ID); return err },
		"update":  func() error { _, err := r.m.Update(ctx, "alpha", "1.1"); return err },
		"change": func() error {
			_, _, err := r.m.PatchIf("alpha", PatchRequest{Settings: Settings{DisplayName: ptr("Back")}}, Condition{})
			return err
		},
		"secrets": func() error {
			pw := "a password 1"
			_, _, _, err := r.m.SetSecretsIf("alpha", SecretsRequest{ServerPassword: &pw}, Condition{})
			return err
		},
		"steam token": func() error { _, err := r.m.SteamToken(ctx, "alpha", ""); return err },
		"delete":      func() error { _, err := r.m.Delete(ctx, "alpha", false); return err },
	}
	results := make(chan [2]any, len(calls))
	for name, call := range calls {
		go func() { results <- [2]any{name, call()} }()
	}
	// Each has got the instance and waits for its lock (a call that is
	// slower than this gets "not found" from its lookup, which proves less
	// but passes too).
	time.Sleep(500 * time.Millisecond)
	close(block.release)
	if err := <-deleted; err != nil {
		t.Fatalf("delete: %v", err)
	}
	for range calls {
		res := <-results
		if err, _ := res[1].(error); !fault.Is(err, fault.NotFound) {
			t.Errorf("%s after the delete: %v, want not found", res[0], err)
		}
	}
	if pr, err := r.m.sup.Status("alpha"); err == nil && pr.Running {
		if p, err := os.FindProcess(pr.PID); err == nil {
			p.Kill()
		}
		t.Fatal("a server was launched for the deleted instance")
	}
	if _, err := os.Stat(filepath.Join(r.st.Path(), filepath.FromSlash(instDir("alpha")))); !os.IsNotExist(err) {
		t.Fatalf("the deleted instance's folder is back: %v", err)
	}
	if _, err := r.m.Get("alpha"); !fault.Is(err, fault.NotFound) {
		t.Fatalf("get: %v", err)
	}
	// The name is free again.
	if _, err := r.m.Create(CreateRequest{Name: "alpha", Settings: Settings{BindIP: ptr("127.0.0.1"), Rules: fastRules(nil)}}); err != nil {
		t.Fatalf("create again: %v", err)
	}
}
