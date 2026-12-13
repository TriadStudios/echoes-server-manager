package instances

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/TriadStudios/echoes-server-manager/internal/fault"
	"github.com/TriadStudios/echoes-server-manager/internal/testkit"
)

// An instance's cluster reaches its server as -ClusterId=<cluster>; an
// instance without one passes no such switch. A cluster set or changed is a
// value on the command line like any other (one the pattern takes, but that
// holds a name the engine searches for, is refused), and a cluster stored
// before that is named in unsafe_stored_settings instead of being refused.
// A rule may not name the switch, which is ESM's own.
func TestClusterReachesTheServer(t *testing.T) {
	r := newRig(t, nil)
	r.install(testkit.BuildOptions{Version: "1.0"})
	ctx := context.Background()
	v, err := r.m.Create(CreateRequest{Name: "alpha", Settings: Settings{BindIP: ptr("127.0.0.1"), Rules: fastRules(nil), Cluster: ptr("pve-main")}})
	if err != nil {
		t.Fatal(err)
	}
	r.create("beta", nil)
	for _, name := range []string{"alpha", "beta"} {
		if _, err := r.m.Start(ctx, name, true); err != nil {
			t.Fatal(err)
		}
	}
	if raw := r.rawOutput("alpha"); !strings.Contains(raw, "-ClusterId=pve-main") {
		t.Fatalf("the server of a cluster instance was not given its cluster:\n%s", raw)
	}
	if raw := r.rawOutput("beta"); strings.Contains(strings.ToLower(raw), "clusterid") {
		t.Fatalf("the server of an instance without a cluster was given one:\n%s", raw)
	}
	if v.Cluster != "pve-main" || len(v.UnsafeStoredSettings) != 0 {
		t.Fatalf("created %+v", v.Instance)
	}

	for _, c := range []string{"x-tracehost", "a-ansimalloc", "multihome"} {
		_, _, err := r.m.Patch("beta", PatchRequest{Settings: Settings{Cluster: ptr(c)}})
		if fault.CodeOf(err) != "unsafe_argument" || !strings.Contains(err.Error(), "cluster") {
			t.Errorf("cluster %q: %v", c, err)
		}
		if _, err := r.m.Create(CreateRequest{Name: "gamma", Settings: Settings{Cluster: ptr(c)}}); fault.CodeOf(err) != "unsafe_argument" {
			t.Errorf("create with cluster %q: %v", c, err)
		}
	}
	if _, _, err := r.m.Patch("beta", PatchRequest{Settings: Settings{Rules: fastRules(map[string]string{"ClusterId": "x"})}}); err == nil ||
		!strings.Contains(err.Error(), "set by ESM itself") {
		t.Fatalf("a rule naming -ClusterId: %v", err)
	}

	// One stored by an earlier version, which did not pass it, is named.
	in := Instance{Name: "old", Cluster: "x-tracehost", World: "old", MaxPlayers: 1}
	if got := in.storedUnsafe(Secrets{}); !slices.Contains(got, "cluster") {
		t.Fatalf("stored unsafe: %q", got)
	}
	in.Cluster = "pve-main"
	if got := in.storedUnsafe(Secrets{}); slices.Contains(got, "cluster") {
		t.Fatalf("stored unsafe: %q", got)
	}
}
