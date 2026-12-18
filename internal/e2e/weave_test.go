package e2e

import (
	"net/http"
	"strings"
	"testing"

	"github.com/TriadStudios/echoes-server-manager/internal/api"
	"github.com/TriadStudios/echoes-server-manager/internal/gameserver"
	"github.com/TriadStudios/echoes-server-manager/internal/testkit"
)

// Weave Data through the API: off for a new instance; refused without a
// cluster (422); shared tribes refused until confirmed (409
// share_tribes_unconfirmed, the warning in the message), then shown on the
// instance and in the cluster list; never sent by a site token (403); and
// the snapshots of the clusters' folders listed to any reader (none yet
// here, kept 14 days by default), a bad cluster name 422.
func TestWeaveDataThroughTheAPI(t *testing.T) {
	t.Parallel()
	h := newESM(t)
	h.install(testkit.BuildOptions{Version: "1.0"})
	if v := h.create("alpha", "", nil); v.WeaveData || v.ShareTribes {
		t.Fatalf("made with Weave Data on: %+v", v)
	}
	var eb api.ErrorBody
	if st := h.call("PATCH", "/api/v1/instances/alpha", h.admin, map[string]any{"weave_data": true}, &eb); st != http.StatusUnprocessableEntity ||
		eb.Error.Code != "invalid" || !strings.Contains(eb.Error.Message, "cluster") {
		t.Fatalf("Weave Data with no cluster: %d %+v", st, eb)
	}
	var ch api.InstanceChange
	h.must(http.StatusOK, "PATCH", "/api/v1/instances/alpha", map[string]any{"weave_data": true, "cluster": "eu-1"}, &ch)
	if !ch.WeaveData || ch.ShareTribes {
		t.Fatalf("Weave Data on: %+v", ch)
	}
	eb = api.ErrorBody{}
	if st := h.call("PATCH", "/api/v1/instances/alpha", h.admin, map[string]any{"share_tribes": true}, &eb); st != http.StatusConflict ||
		eb.Error.Code != "share_tribes_unconfirmed" || !strings.Contains(eb.Error.Message, gameserver.ShareTribesWarning) {
		t.Fatalf("shared tribes unconfirmed: %d %+v", st, eb)
	}
	h.must(http.StatusOK, "PATCH", "/api/v1/instances/alpha", map[string]any{"share_tribes": true, "confirm_share_tribes": true}, &ch)
	if !ch.WeaveData || !ch.ShareTribes {
		t.Fatalf("shared tribes confirmed: %+v", ch)
	}
	var cl api.ClusterList
	h.must(http.StatusOK, "GET", "/api/v1/clusters", nil, &cl)
	if len(cl.Clusters) != 1 || len(cl.Clusters[0].WeaveData) != 1 || len(cl.Clusters[0].ShareTribes) != 1 {
		t.Fatalf("clusters: %+v", cl)
	}

	site := h.token("site")
	for _, f := range []string{"weave_data", "share_tribes", "confirm_share_tribes"} {
		if st, code := h.callAs(site, "", "PATCH", "/api/v1/instances/alpha", map[string]any{f: false}); st != http.StatusForbidden || code != "forbidden" {
			t.Errorf("site role, %s: %d %s", f, st, code)
		}
	}

	read := h.token("read")
	var sl api.ClusterSnapshotList
	if st := h.call("GET", "/api/v1/cluster-snapshots", read, nil, &sl); st != http.StatusOK || sl.Snapshots == nil || len(sl.Snapshots) != 0 || sl.KeepDays != 14 {
		t.Fatalf("snapshots: %d %+v", st, sl)
	}
	if st := h.call("GET", "/api/v1/cluster-snapshots?cluster=eu-1", read, nil, &sl); st != http.StatusOK {
		t.Fatalf("snapshots of a cluster: %d", st)
	}
	if st := h.call("GET", "/api/v1/cluster-snapshots?cluster=EU_1", read, nil, &eb); st != http.StatusUnprocessableEntity {
		t.Fatalf("snapshots of a bad cluster name: %d %+v", st, eb)
	}
}

// The command line: create --weave-data needs --cluster; weave-data turns it
// on and off in one line; turning shared tribes on is refused with the
// warning and the flag to add, and taken with --confirm-share-tribes;
// cluster-snapshots says in one line that there are none yet.
func TestWeaveDataOnTheCommandLine(t *testing.T) {
	t.Parallel()
	h := newESM(t)
	h.install(testkit.BuildOptions{Version: "1.0"})
	if code, _, errOut := h.runCLI("create", "gamma", "--bind", "127.0.0.1", "--weave-data"); code == 0 || !strings.Contains(errOut, "needs a cluster") {
		t.Fatalf("create --weave-data without a cluster: %d %q", code, errOut)
	}
	code, out, errOut := h.runCLI("create", "gamma", "--bind", "127.0.0.1", "--cluster", "eu-1", "--weave-data")
	if code != 0 || !strings.Contains(oneLine(t, "create", out), "Weave Data on") {
		t.Fatalf("create --weave-data: %d %q %q", code, out, errOut)
	}
	code, _, errOut = h.runCLI("weave-data", "gamma", "on", "--share-tribes=true")
	if code == 0 || !strings.Contains(errOut, "ALL tribes on this server are wiped") || !strings.Contains(errOut, "--confirm-share-tribes") {
		t.Fatalf("shared tribes unconfirmed: %d %q", code, errOut)
	}
	code, out, errOut = h.runCLI("weave-data", "gamma", "on", "--share-tribes=true", "--confirm-share-tribes")
	if code != 0 || oneLine(t, "weave-data", out) != "gamma: Weave Data on in cluster eu-1, with shared tribes" {
		t.Fatalf("shared tribes confirmed: %d %q %q", code, out, errOut)
	}
	code, out, errOut = h.runCLI("weave-data", "gamma", "off")
	if code != 0 || !strings.HasPrefix(oneLine(t, "weave-data off", out), "gamma: Weave Data off") {
		t.Fatalf("off: %d %q %q", code, out, errOut)
	}
	if code, _, _ := h.runCLI("weave-data", "gamma", "maybe"); code == 0 {
		t.Fatal("weave-data took maybe")
	}
	code, out, errOut = h.runCLI("cluster-snapshots")
	if code != 0 || oneLine(t, "cluster-snapshots", out) != "no cluster snapshots (kept 14 days)" {
		t.Fatalf("cluster-snapshots: %d %q %q", code, out, errOut)
	}
}
