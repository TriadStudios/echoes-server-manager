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

// Weave Data reaches the game as -ClusterEnabled=True and -ClusterDir=<the
// shared folder>, and shared tribes as -ClusterShareTribes=True, right after
// -ClusterId, and only with a cluster, a folder and Weave Data on: an
// instance without Weave Data passes none of them, never one that says
// False, so its command line is the one it had before. The engine finds each
// on the line as given (a folder with a space too), and all four switches,
// ARK's -ClusterDirOverride among them, are ESM's own.
func TestWeaveDataSwitches(t *testing.T) {
	base := goldenLaunch()
	base.ClusterID = "pve-main"
	plain := base.Args()
	cases := []struct {
		name  string
		tune  func(*Launch)
		extra []string
	}{
		{"off", func(l *Launch) {}, nil},
		{"shared tribes without weave data", func(l *Launch) { l.ShareTribes, l.ClusterDir = true, "/srv/durinn/clusters" }, nil},
		{"weave data without a folder", func(l *Launch) { l.WeaveData = true }, nil},
		{"weave data without a cluster", func(l *Launch) { l.WeaveData, l.ClusterDir, l.ClusterID = true, "/srv/durinn/clusters", "" }, nil},
		{"weave data", func(l *Launch) { l.WeaveData, l.ClusterDir = true, "/srv/durinn/clusters" },
			[]string{"-ClusterEnabled=True", "-ClusterDir=/srv/durinn/clusters"}},
		{"weave data and shared tribes", func(l *Launch) { l.WeaveData, l.ShareTribes, l.ClusterDir = true, true, "/srv/durinn/clusters" },
			[]string{"-ClusterEnabled=True", "-ClusterDir=/srv/durinn/clusters", "-ClusterShareTribes=True"}},
	}
	for _, c := range cases {
		l := base
		c.tune(&l)
		argv := l.Args()
		i := slices.Index(argv, "-abslog=/srv/durinn/instances/alpha/logs/server.log")
		after := 2
		if l.ClusterID == "" {
			after = 1
		}
		want := slices.Concat(plain[:i+after], c.extra, plain[i+after:])
		if l.ClusterID == "" {
			want = slices.DeleteFunc(slices.Clone(want), func(a string) bool { return strings.HasPrefix(a, "-ClusterId=") })
		}
		if !slices.Equal(argv, want) {
			t.Errorf("%s: argv\n got %q\nwant %q", c.name, argv, want)
		}
		if c.extra == nil {
			for _, a := range argv {
				if low := strings.ToLower(a); strings.HasPrefix(low, "-clusterenabled") || strings.HasPrefix(low, "-clusterdir") ||
					strings.HasPrefix(low, "-clustersharetribes") {
					t.Errorf("%s: passes %q", c.name, a)
				}
			}
		}
	}

	l := base
	l.WeaveData, l.ShareTribes, l.ClusterDir = true, true, "/srv/durinn root/clusters"
	line := cmdline.Join(l.Args())
	for name, want := range map[string]string{"ClusterEnabled": "True", "ClusterDir": "/srv/durinn root/clusters",
		"ClusterShareTribes": "True", "ClusterId": "pve-main"} {
		if got, ok := cmdline.Value(line, name); !ok || got != want {
			t.Errorf("the line holds %s as %q (found: %v): %q", name, got, ok, line)
		}
	}
	for _, k := range []string{"ClusterEnabled", "-clusterenabled", "ClusterDir", "CLUSTERDIR", "ClusterDirOverride",
		"-ClusterDirOverride", "ClusterShareTribes", "clustersharetribes"} {
		if !IsReservedSwitch(k) {
			t.Errorf("%q is not reserved", k)
		}
	}
	// The tuning keys of the catalog are rules, not ESM's own.
	for _, s := range GameSettings() {
		if s.Group == GroupCluster && (IsReservedSwitch(s.Key) || !strings.HasPrefix(s.Key, "Cluster")) {
			t.Errorf("%s: a Weave Data setting is a rule named -Cluster<Key>", s.Key)
		}
	}
	if !strings.Contains(ShareTribesWarning, "ALL tribes on this server are wiped") {
		t.Errorf("the warning: %q", ShareTribesWarning)
	}
}
