package gameserver

import (
	"slices"
	"strings"
	"testing"

	"github.com/TriadStudios/echoes-server-manager/internal/testkit/cmdline"
)

// An instance's cluster reaches the game as -ClusterId=<cluster>, one
// argument right after -abslog, and nothing is passed without one. The
// engine finds it on the line as the cluster and nothing else, the switch is
// ESM's own (a rule or an extra argument may not name it), and a cluster
// that the pattern lets through but that breaks a rule of the command line
// is refused by CheckValue.
func TestClusterIDIsPassed(t *testing.T) {
	l := goldenLaunch()
	l.ClusterID = "pve-main"
	argv := l.Args()
	i := slices.Index(argv, "-abslog=/srv/durinn/instances/alpha/logs/server.log")
	if i < 0 || i+1 >= len(argv) || argv[i+1] != "-ClusterId=pve-main" {
		t.Fatalf("argv %q", argv)
	}
	if n := len(argv) - len(goldenLaunch().Args()); n != 1 {
		t.Fatalf("the cluster added %d arguments: %q", n, argv)
	}
	line := cmdline.Join(argv)
	if got, ok := cmdline.Value(line, "ClusterId"); !ok || got != "pve-main" {
		t.Fatalf("the line holds ClusterId as %q (found: %v): %q", got, ok, line)
	}
	for _, a := range goldenLaunch().Args() {
		if strings.HasPrefix(strings.ToLower(a), "-clusterid") {
			t.Fatalf("an instance without a cluster passes %q", a)
		}
	}
	for _, k := range []string{"ClusterId", "-clusterid", "CLUSTERID"} {
		if !IsReservedSwitch(k) {
			t.Errorf("%q is not reserved", k)
		}
	}
	for _, c := range []string{"pve-main", "eu1", "a", "x-1"} {
		if why, bad := CheckValue(c); bad {
			t.Errorf("cluster %q refused: %s", c, why)
		}
	}
	for _, c := range []string{"x-tracehost", "a-ansimalloc", "-pvp"} {
		if _, bad := CheckValue(c); !bad {
			t.Errorf("cluster %q taken", c)
		}
	}
}
