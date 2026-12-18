package cli

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/TriadStudios/echoes-server-manager/internal/api"
	"github.com/TriadStudios/echoes-server-manager/internal/instances"
)

// confirmHint follows the refusal of a change that puts shared tribes in
// force: what to add on this command line.
const confirmHint = " On this command line: repeat it with --confirm-share-tribes."

// withConfirmHint adds confirmHint to the refusal of a change that puts
// shared tribes in force, and returns any other error as it is.
func withConfirmHint(err error) error {
	var re *remoteError
	if errors.As(err, &re) && re.Code == instances.CodeShareTribesUnconfirmed {
		return &remoteError{Status: re.Status, Code: re.Code, Message: re.Message + confirmHint}
	}
	return err
}

// weaveDataCmd is esm weave-data <name> on|off [--share-tribes=true|false]
// [--confirm-share-tribes]: it turns Weave Data of an instance on or off and,
// with --share-tribes, shared tribes. A change that puts shared tribes in
// force is refused, with the warning, until it is repeated with
// --confirm-share-tribes.
func (e *env) weaveDataCmd(args []string) error {
	fs := e.flags("weave-data")
	share := fs.Bool("share-tribes", false, "shared tribes on (true) or off (false); left as they are when not given")
	confirm := fs.Bool("confirm-share-tribes", false, "confirm that shared tribes may wipe every tribe of the server (see the warning)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 || pos[1] != "on" && pos[1] != "off" {
		return usageErr("weave-data needs an instance name and on or off")
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	on := pos[1] == "on"
	req := instances.PatchRequest{ConfirmShareTribes: *confirm, Settings: instances.Settings{WeaveData: &on}}
	if given["share-tribes"] {
		req.ShareTribes = share
	}
	c, err := e.client()
	if err != nil {
		return err
	}
	var out api.InstanceChange
	if err := c.do(e.ctx, "PATCH", "/api/v1/instances/"+url.PathEscape(pos[0]), req, &out); err != nil {
		return withConfirmHint(err)
	}
	line := describeWeave(out.Name, out.Cluster, out.WeaveData, out.ShareTribes)
	if out.RestartRequired {
		line += "; the running server gets it at its next start"
	}
	return e.result(out, warn(line, out.Warnings, out.UnsafeStoredSettings))
}

// describeWeave says in one line what Weave Data an instance has.
func describeWeave(name, cluster string, weave, share bool) string {
	switch {
	case !weave && share:
		return name + ": Weave Data off (shared tribes are set, and reach the server only with Weave Data on)"
	case !weave:
		return name + ": Weave Data off"
	case cluster == "":
		return name + ": Weave Data on, but no cluster: the server is not given it"
	case share:
		return name + ": Weave Data on in cluster " + cluster + ", with shared tribes"
	default:
		return name + ": Weave Data on in cluster " + cluster + ", tribes not shared"
	}
}

// clusterSnapshotsCmd is esm cluster-snapshots [--cluster C]: the daily
// snapshots of the clusters' Weave Data folders, one line, or the list with
// --json.
func (e *env) clusterSnapshotsCmd(args []string) error {
	fs := e.flags("cluster-snapshots")
	cluster := fs.String("cluster", "", "only the snapshots of this cluster")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usageErr("cluster-snapshots takes no arguments")
	}
	c, err := e.client()
	if err != nil {
		return err
	}
	path := "/api/v1/cluster-snapshots"
	if *cluster != "" {
		path += "?cluster=" + url.QueryEscape(*cluster)
	}
	var out api.ClusterSnapshotList
	if err := c.do(e.ctx, "GET", path, nil, &out); err != nil {
		return err
	}
	return e.result(out, describeSnapshots(out))
}

// describeSnapshots says in one line how many snapshots there are, of how
// many clusters, the newest of each, and how long they are kept.
func describeSnapshots(l api.ClusterSnapshotList) string {
	keep := "kept " + plural(l.KeepDays, "day", "days")
	if len(l.Snapshots) == 0 {
		return "no cluster snapshots (" + keep + ")"
	}
	var newest []string
	seen := map[string]bool{}
	var bytes int64
	for _, s := range l.Snapshots { // newest first
		bytes += s.SizeBytes
		if seen[s.Cluster] {
			continue
		}
		seen[s.Cluster] = true
		n := fmt.Sprintf("%s newest %s (%s, %s", s.Cluster, s.ID, byteSize(s.SizeBytes), ago(s.Created))
		if k := len(s.Skipped) + len(s.Changed); k > 0 {
			n += ", " + strconv.Itoa(k) + " entries skipped or changed while copied"
		}
		newest = append(newest, n+")")
	}
	return fmt.Sprintf("%s of %s, %s, %s: %s", plural(len(l.Snapshots), "cluster snapshot", "cluster snapshots"),
		plural(len(seen), "cluster", "clusters"), byteSize(bytes), keep, strings.Join(newest, "; "))
}
