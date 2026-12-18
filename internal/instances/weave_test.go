package instances

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/config"
	"github.com/TriadStudios/echoes-server-manager/internal/fault"
	"github.com/TriadStudios/echoes-server-manager/internal/gameserver"
	"github.com/TriadStudios/echoes-server-manager/internal/testkit"
)

// Weave Data is off unless an operator turns it on: an instance in a
// cluster, as every instance made before ESM knew weave_data is, keeps the
// command line it had (no -ClusterEnabled, -ClusterDir or
// -ClusterShareTribes), writes no weave-data.json, and shows weave_data and
// share_tribes off. Turned on, with shared tribes confirmed, its server is
// given all three and the shared folder <root>/clusters/<cluster> is made;
// the settings outlast a restart of ESM.
func TestWeaveDataReachesTheServer(t *testing.T) {
	r := newRig(t, nil)
	r.install(testkit.BuildOptions{Version: "1.0"})
	ctx := context.Background()
	v, err := r.m.Create(CreateRequest{Name: "alpha", Settings: Settings{BindIP: ptr("127.0.0.1"), Rules: fastRules(nil), Cluster: ptr("pve-main")}})
	if err != nil {
		t.Fatal(err)
	}
	if v.WeaveData || v.ShareTribes || v.Weave != (WeaveSettings{}) {
		t.Fatalf("made with Weave Data on: %+v", v)
	}
	if r.st.Exists(weaveFile("alpha")) {
		t.Fatal("an instance without Weave Data has a weave-data.json")
	}
	if _, err := r.m.Start(ctx, "alpha", true); err != nil {
		t.Fatal(err)
	}
	raw := r.rawOutput("alpha")
	if !strings.Contains(raw, "-ClusterId=pve-main") {
		t.Fatalf("no cluster:\n%s", raw)
	}
	for _, s := range []string{"ClusterEnabled", "ClusterDir", "ClusterShareTribes"} {
		if strings.Contains(raw, "-"+s) {
			t.Fatalf("an instance with Weave Data off passes -%s:\n%s", s, raw)
		}
	}
	if r.st.Exists(clustersDir) {
		t.Fatal("the shared folder was made for an instance with Weave Data off")
	}

	v, _, err = r.m.Patch("alpha", PatchRequest{ConfirmShareTribes: true, Settings: Settings{WeaveData: ptr(true), ShareTribes: ptr(true)}})
	if err != nil {
		t.Fatal(err)
	}
	if !v.WeaveData || !v.ShareTribes {
		t.Fatalf("view: %+v", v)
	}
	if _, err := r.m.Restart(ctx, "alpha", "test", true); err != nil {
		t.Fatal(err)
	}
	r.waitState("alpha", Running, 20*time.Second)
	dir, err := r.st.Abs(clustersDir)
	if err != nil {
		t.Fatal(err)
	}
	raw = r.rawOutput("alpha")
	for _, s := range []string{"-ClusterEnabled=True", "-ClusterDir=" + dir, "-ClusterShareTribes=True"} {
		if !strings.Contains(raw, s) {
			t.Fatalf("the server was not given %s:\n%s", s, raw)
		}
	}
	if fi, err := r.st.Stat(clusterDir("pve-main")); err != nil || !fi.IsDir() {
		t.Fatalf("the shared folder of the cluster: %v %v", fi, err)
	}

	// The settings are read back by a new manager, and the cluster list
	// names who has them on.
	m := r.newManager(&recordSup{})
	defer m.Close()
	got, err := m.Get("alpha")
	if err != nil || !got.WeaveData || !got.ShareTribes {
		t.Fatalf("after a restart of ESM: %+v %v", got, err)
	}
	cl := m.Clusters()
	if len(cl) != 1 || !slices.Equal(cl[0].WeaveData, []string{"alpha"}) || !slices.Equal(cl[0].ShareTribes, []string{"alpha"}) {
		t.Fatalf("clusters: %+v", cl)
	}
}

// Weave Data needs a cluster: it cannot be turned on without one, and the
// cluster cannot be cleared while it is on; both together are fine. Shared
// tribes without Weave Data pass nothing.
func TestWeaveDataNeedsACluster(t *testing.T) {
	r := newRig(t, nil)
	r.install(testkit.BuildOptions{Version: "1.0"})
	if _, err := r.m.Create(CreateRequest{Name: "alpha", Settings: Settings{BindIP: ptr("127.0.0.1"), WeaveData: ptr(true)}}); fault.KindOf(err) != fault.Invalid ||
		!strings.Contains(err.Error(), "needs a cluster") {
		t.Fatalf("made with Weave Data and no cluster: %v", err)
	}
	if r.st.Exists(instDir("alpha")) {
		t.Fatal("a refused create left a folder")
	}
	r.create("alpha", nil)
	if _, _, err := r.m.Patch("alpha", PatchRequest{Settings: Settings{WeaveData: ptr(true)}}); fault.KindOf(err) != fault.Invalid {
		t.Fatalf("Weave Data on with no cluster: %v", err)
	}
	if _, _, err := r.m.Patch("alpha", PatchRequest{Settings: Settings{WeaveData: ptr(true), Cluster: ptr("pve-main")}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.m.Patch("alpha", PatchRequest{Settings: Settings{Cluster: ptr("")}}); fault.KindOf(err) != fault.Invalid ||
		!strings.Contains(err.Error(), "weave_data is on") {
		t.Fatalf("cluster cleared with Weave Data on: %v", err)
	}
	v, _, err := r.m.Patch("alpha", PatchRequest{Settings: Settings{Cluster: ptr(""), WeaveData: ptr(false)}})
	if err != nil || v.WeaveData || v.Cluster != "" {
		t.Fatalf("both off: %+v %v", v, err)
	}
	// Written as off, not left as it was.
	var w WeaveSettings
	if err := r.st.ReadJSON(weaveFile("alpha"), &w); err != nil || w != (WeaveSettings{}) {
		t.Fatalf("weave-data.json: %+v %v", w, err)
	}

	// Without a cluster, or without Weave Data, nothing reaches the line.
	for _, in := range []Instance{
		{Name: "a", World: "a", MaxPlayers: 1, Weave: WeaveSettings{WeaveData: true, ShareTribes: true}},
		{Name: "a", World: "a", MaxPlayers: 1, Cluster: "pve-main", Weave: WeaveSettings{ShareTribes: true}},
	} {
		l, err := r.m.launchOf(in, Secrets{}, "Map")
		if err != nil {
			t.Fatal(err)
		}
		if l.ClusterDir != "" || l.WeaveData || l.ShareTribes {
			t.Fatalf("%+v: %+v", in.Weave, l)
		}
	}
	// One stored with Weave Data on and no cluster (an earlier release
	// cleared the cluster) is warned about.
	in := Instance{Name: "a", World: "a", MaxPlayers: 1, Weave: WeaveSettings{WeaveData: true}}
	if w := r.m.warnings(View{Instance: in}, false); !slices.Contains(w, WarnWeaveDataWithoutCluster) {
		t.Fatalf("warnings: %q", w)
	}
}

// Shared tribes can wipe a server's tribes, so the change that puts them in
// force (Weave Data and shared tribes on, with a cluster) is refused with
// share_tribes_unconfirmed and the warning unless it is confirmed: on a
// create, on turning either on, and on a move to another cluster. A change
// that leaves them as they were, and setting share_tribes while Weave Data
// is off, need no confirmation.
func TestShareTribesNeedsConfirmation(t *testing.T) {
	r := newRig(t, nil)
	r.install(testkit.BuildOptions{Version: "1.0"})
	unconfirmed := func(what string, err error) {
		t.Helper()
		if fault.CodeOf(err) != CodeShareTribesUnconfirmed || fault.KindOf(err) != fault.Conflict ||
			!strings.Contains(err.Error(), gameserver.ShareTribesWarning) || !strings.Contains(err.Error(), "confirm_share_tribes") {
			t.Fatalf("%s: %v", what, err)
		}
	}
	all := Settings{BindIP: ptr("127.0.0.1"), Cluster: ptr("pve-main"), WeaveData: ptr(true), ShareTribes: ptr(true)}
	_, err := r.m.Create(CreateRequest{Name: "alpha", Settings: all})
	unconfirmed("create", err)
	if r.st.Exists(instDir("alpha")) {
		t.Fatal("a refused create left a folder")
	}
	if _, err := r.m.Create(CreateRequest{Name: "alpha", ConfirmShareTribes: true, Settings: all}); err != nil {
		t.Fatal(err)
	}

	r.create("beta", nil)
	if _, _, err := r.m.Patch("beta", PatchRequest{Settings: Settings{Cluster: ptr("pve-main"), WeaveData: ptr(true)}}); err != nil {
		t.Fatal(err)
	}
	_, _, err = r.m.Patch("beta", PatchRequest{Settings: Settings{ShareTribes: ptr(true)}})
	unconfirmed("share_tribes on", err)
	if v, _ := r.m.Get("beta"); v.ShareTribes {
		t.Fatal("a refused change was kept")
	}
	if _, _, err := r.m.Patch("beta", PatchRequest{ConfirmShareTribes: true, Settings: Settings{ShareTribes: ptr(true)}}); err != nil {
		t.Fatal(err)
	}
	// Other changes need nothing more.
	if _, _, err := r.m.Patch("beta", PatchRequest{Settings: Settings{MaxPlayers: ptr(10)}}); err != nil {
		t.Fatal(err)
	}
	// Another cluster is a first start with shared tribes there.
	_, _, err = r.m.Patch("beta", PatchRequest{Settings: Settings{Cluster: ptr("pvp-main")}})
	unconfirmed("another cluster", err)

	// Off, share_tribes is only stored; Weave Data back on needs the
	// confirmation.
	if _, _, err := r.m.Patch("beta", PatchRequest{Settings: Settings{WeaveData: ptr(false)}}); err != nil {
		t.Fatal(err)
	}
	r.create("gamma", nil)
	if _, _, err := r.m.Patch("gamma", PatchRequest{Settings: Settings{ShareTribes: ptr(true)}}); err != nil {
		t.Fatalf("share_tribes with Weave Data off: %v", err)
	}
	_, _, err = r.m.Patch("beta", PatchRequest{Settings: Settings{WeaveData: ptr(true)}})
	unconfirmed("Weave Data back on", err)
}

// Every Weave Data switch is ESM's own: a rule or an extra argument naming
// one, in any case and with ARK's -ClusterDirOverride, is refused.
func TestWeaveSwitchesAreReserved(t *testing.T) {
	r := newRig(t, nil)
	r.install(testkit.BuildOptions{Version: "1.0"})
	r.create("alpha", nil)
	for _, k := range []string{"ClusterEnabled", "clusterdir", "ClusterDirOverride", "ClusterShareTribes"} {
		_, _, err := r.m.Patch("alpha", PatchRequest{Settings: Settings{Rules: fastRules(map[string]string{k: "True"})}})
		if err == nil || !strings.Contains(err.Error(), "set by ESM itself") {
			t.Errorf("rule %s: %v", k, err)
		}
		_, _, err = r.m.Patch("alpha", PatchRequest{Settings: Settings{ExtraArgs: &[]string{"-" + k + "=x"}}})
		if err == nil || !strings.Contains(err.Error(), "set by ESM itself") {
			t.Errorf("extra argument -%s: %v", k, err)
		}
	}
	// The tuning keys of the catalog are rules.
	if _, _, err := r.m.Patch("alpha", PatchRequest{Settings: Settings{Rules: fastRules(map[string]string{"ClusterMaxUploadedItems": "10"})}}); err != nil {
		t.Fatal(err)
	}
}

// A cluster in use gets a snapshot of its folder once a day: a gzip tar of
// every file and folder below it, cluster.key included, kept in
// backups/_clusters/<cluster>/<id>/ with its meta.json, and listed. A
// cluster with Weave Data off, or whose folder is not there yet, gets none.
// Snapshots older than cluster_snapshot_days are deleted, but the newest of
// a cluster always stays, and what an unfinished one left is cleared.
func TestClusterSnapshots(t *testing.T) {
	three := 3
	r := newRig(t, func(c *config.Config) { c.ClusterSnapshotDays = &three })
	r.install(testkit.BuildOptions{Version: "1.0"})
	t0 := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	if made := r.m.snapshotClusters(t0); len(made) != 0 {
		t.Fatalf("snapshots with no cluster in use: %+v", made)
	}
	if _, err := r.m.Create(CreateRequest{Name: "alpha", Settings: Settings{BindIP: ptr("127.0.0.1"), Cluster: ptr("pve-main")}}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.MkdirAll(clusterDir("pve-main")+"/data/abc", 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"cluster.key": "0123456789abcdef0123456789abcdef", "data/abc/entry.json": `{"a":1}`, "ledger/2026-12-01.log": "line\n"}
	for f, body := range files {
		if err := r.st.WriteFile(clusterDir("pve-main")+"/"+f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if made := r.m.snapshotClusters(t0); len(made) != 0 {
		t.Fatalf("a snapshot of a cluster with Weave Data off: %+v", made)
	}
	if _, _, err := r.m.Patch("alpha", PatchRequest{Settings: Settings{WeaveData: ptr(true)}}); err != nil {
		t.Fatal(err)
	}
	r.create("beta", nil)
	if _, _, err := r.m.Patch("beta", PatchRequest{Settings: Settings{WeaveData: ptr(true), Cluster: ptr("pvp-main")}}); err != nil {
		t.Fatal(err)
	}
	made := r.m.snapshotClusters(t0)
	if len(made) != 1 || made[0].Cluster != "pve-main" || made[0].Files != 3 || made[0].ID != "20261201T030000Z-daily" {
		t.Fatalf("made: %+v (pvp-main has no folder yet)", made)
	}
	// The archive holds the folder.
	f, err := r.st.Open(clusterSnapshotDir("pve-main", made[0].ID) + "/" + clusterArchive)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	got := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			got[strings.TrimPrefix(h.Name, "pve-main/")] = string(b)
		}
	}
	f.Close()
	if len(got) != len(files) {
		t.Fatalf("archive: %q", got)
	}
	for k, v := range files {
		if got[k] != v {
			t.Errorf("%s: %q, want %q", k, got[k], v)
		}
	}

	// Not again within the day; again after it.
	if made := r.m.snapshotClusters(t0.Add(23 * time.Hour)); len(made) != 0 {
		t.Fatalf("again within the day: %+v", made)
	}
	if made := r.m.snapshotClusters(t0.Add(25 * time.Hour)); len(made) != 1 {
		t.Fatalf("the next day: %+v", made)
	}
	if made := r.m.snapshotClusters(t0.Add(50 * time.Hour)); len(made) != 1 {
		t.Fatalf("the day after: %+v", made)
	}
	list, err := r.m.ClusterSnapshots("")
	if err != nil || len(list) != 3 || list[0].Created.Before(list[2].Created) {
		t.Fatalf("list: %+v %v", list, err)
	}
	// Three days on, the older ones are gone.
	if err := r.st.MkdirAll(clusterSnapshotsDir+"/pve-main/.tmp-20261201T000000Z-daily", 0o700); err != nil {
		t.Fatal(err)
	}
	made = r.m.snapshotClusters(t0.Add(6 * 24 * time.Hour))
	list, _ = r.m.ClusterSnapshots("pve-main")
	if len(made) != 1 || len(list) != 1 || list[0].ID != made[0].ID {
		t.Fatalf("after pruning: %+v", list)
	}
	if r.st.Exists(clusterSnapshotsDir + "/pve-main/.tmp-20261201T000000Z-daily") {
		t.Fatal("an unfinished snapshot was left")
	}
	// A cluster no longer in use keeps its newest, however old.
	if _, _, err := r.m.Patch("alpha", PatchRequest{Settings: Settings{WeaveData: ptr(false)}}); err != nil {
		t.Fatal(err)
	}
	if made := r.m.snapshotClusters(t0.Add(30 * 24 * time.Hour)); len(made) != 0 {
		t.Fatalf("a snapshot of a cluster not in use: %+v", made)
	}
	if list, _ := r.m.ClusterSnapshots("pve-main"); len(list) != 1 {
		t.Fatalf("the newest was deleted: %+v", list)
	}
	if _, err := r.m.ClusterSnapshots("Bad_Name"); fault.KindOf(err) != fault.Invalid {
		t.Fatalf("a bad cluster: %v", err)
	}
	if list, err := r.m.ClusterSnapshots("nobody"); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("a cluster without snapshots: %v %v", list, err)
	}
}
