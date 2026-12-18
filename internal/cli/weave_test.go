package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/api"
	"github.com/TriadStudios/echoes-server-manager/internal/instances"
)

// The one line of cluster-snapshots counts the snapshots and the clusters
// and names the newest of each, with what it skipped.
func TestDescribeSnapshots(t *testing.T) {
	now := time.Now()
	l := api.ClusterSnapshotList{KeepDays: 14, Snapshots: []instances.ClusterSnapshot{
		{ID: "20261217T030000Z-daily", Cluster: "eu-1", Created: now.Add(-time.Hour), SizeBytes: 2048, Skipped: []string{"x"}},
		{ID: "20261217T020000Z-daily", Cluster: "us-1", Created: now.Add(-2 * time.Hour), SizeBytes: 1024},
		{ID: "20261216T030000Z-daily", Cluster: "eu-1", Created: now.Add(-25 * time.Hour), SizeBytes: 1024},
	}}
	got := describeSnapshots(l)
	for _, want := range []string{"3 cluster snapshots of 2 clusters, 4.0 KiB, kept 14 days", "eu-1 newest 20261217T030000Z-daily (2.0 KiB",
		"1 entries skipped", "us-1 newest 20261217T020000Z-daily"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not hold %q", got, want)
		}
	}
	if strings.Contains(got, "20261216T030000Z") || strings.Contains(got, "ago ago") {
		t.Errorf("%q", got)
	}
}
