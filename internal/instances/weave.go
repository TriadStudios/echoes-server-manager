package instances

// Weave Data.
//
// Weave Data is what the game calls the trade between the servers of one
// cluster: uploads and downloads of items, tames and characters, character
// travel, and, as a choice of its own, one tribe list for the whole cluster
// (EchoesOfDurinn#375, the game's docs/design/CLUSTER-TRANSFER.md). The game
// runs it only when its server is told so (gameserver.ClusterEnabledSwitch)
// and has a cluster id; a cluster id alone only groups servers on the
// website. Official servers already carry a cluster id, so ESM never turns
// Weave Data on by itself: an operator does, for one instance at a time,
// with weave_data.
//
// With weave_data on and a cluster, the server is given the switch that turns
// it on and the folder the servers of a cluster share
// (gameserver.ClusterDirSwitch): <root>/clusters, one folder for every
// instance of this box, made 0700 by ESM (the servers run as ESM's own
// account). The game keeps <root>/clusters/<cluster id>/ in it, with the
// cluster's signing key. The folder is outside every instance's folder,
// which an update or a delete never reaches into, and outside the builds.
// share_tribes adds gameserver.ClusterShareTribesSwitch, only with Weave Data
// on. Every switch is ESM's own (reserved): no rule or extra argument can
// turn Weave Data on, point a server at another folder, or share tribes.
//
// Shared tribes can wipe a server's tribes (gameserver.ShareTribesWarning).
// The wipe happens when a server first starts with shared tribes in force
// in a cluster, so a change that puts them in force (weave_data and
// share_tribes on, with a cluster: turning any of the three on, or moving to
// another cluster while they are on) is refused with the code
// CodeShareTribesUnconfirmed and the warning, unless it carries
// confirm_share_tribes. Setting share_tribes while weave_data is off needs no
// confirmation: the one that turns weave_data on later does.
//
// weave_data and share_tribes are kept in instances/<name>/weave-data.json,
// not in instance.json: an earlier release reads instance.json with every
// unknown field refused, and could not start the instance again if it were
// put back. That release does not look at the file, and so starts the
// instance without Weave Data, which is the safe way round. The file is made
// the first time either is turned on; without it both are off.

import (
	"errors"
	"io/fs"

	"github.com/TriadStudios/echoes-server-manager/internal/fault"
	"github.com/TriadStudios/echoes-server-manager/internal/gameserver"
)

// clustersDir is the folder inside the ESM root that the servers of a
// cluster share (gameserver.ClusterDirSwitch).
const clustersDir = "clusters"

// clusterDir is the folder of one cluster inside clustersDir, which the game
// fills.
func clusterDir(cluster string) string { return clustersDir + "/" + cluster }

// weaveFile is where an instance's weave_data and share_tribes are kept.
func weaveFile(name string) string { return instDir(name) + "/weave-data.json" }

// WeaveSettings are an instance's Weave Data settings, the content of
// weave-data.json.
type WeaveSettings struct {
	// WeaveData turns Weave Data on for the instance's server: with a
	// cluster, it is given gameserver.ClusterEnabledSwitch and the shared
	// folder. Off by default.
	WeaveData bool `json:"weave_data"`
	// ShareTribes gives the servers of the cluster one tribe list
	// (gameserver.ClusterShareTribesSwitch), only together with WeaveData.
	// Off by default.
	ShareTribes bool `json:"share_tribes"`
}

// CodeShareTribesUnconfirmed is the code of a change refused because it puts
// shared tribes in force without confirm_share_tribes.
const CodeShareTribesUnconfirmed = "share_tribes_unconfirmed"

// sharesTribes says whether the server of in is given shared tribes: Weave
// Data and shared tribes on, with a cluster.
func (in Instance) sharesTribes() bool {
	return in.Weave.WeaveData && in.Weave.ShareTribes && in.Cluster != ""
}

// checkWeave checks what a create (old nil) or a change sets about Weave
// Data, beyond Validate: Weave Data needs a cluster, and shared tribes that
// come into force need confirm. Only a change is checked, so an instance
// stored with Weave Data on and no cluster (an earlier release, which does
// not know weave_data, cleared its cluster) loads and takes other changes; its
// server gets no Weave Data switch, and it carries the warning
// weave_data_without_cluster.
func (in Instance) checkWeave(old *Instance, confirm bool) error {
	changed := old == nil || old.Weave != in.Weave || old.Cluster != in.Cluster
	if !changed {
		return nil
	}
	if in.Weave.WeaveData && in.Cluster == "" {
		if old != nil && old.Weave.WeaveData && old.Cluster != "" {
			return invalid("cluster", "cannot be cleared while weave_data is on: the server would trade with no cluster; turn weave_data off first, or in the same change")
		}
		return invalid("weave_data", "needs a cluster: Weave Data runs only between the servers of one cluster; set cluster first, or in the same change")
	}
	if !in.sharesTribes() || confirm {
		return nil
	}
	if old == nil || !old.sharesTribes() || old.Cluster != in.Cluster {
		return fault.New(fault.Conflict, CodeShareTribesUnconfirmed,
			"%s Shared tribes come into force for instance %s with this change (weave_data and share_tribes on, cluster %s) at its server's next start; make the change again with confirm_share_tribes set to true to go ahead",
			gameserver.ShareTribesWarning, in.Name, in.Cluster)
	}
	return nil
}

// readWeave reads the Weave Data settings of the instance name: both off
// when it has no file.
func (m *Manager) readWeave(name string) (WeaveSettings, error) {
	var w WeaveSettings
	err := m.st.ReadJSON(weaveFile(name), &w)
	if errors.Is(err, fs.ErrNotExist) {
		return WeaveSettings{}, nil
	}
	return w, err
}

// storeWeave writes the Weave Data settings of the instance name, whole or
// not at all.
func (m *Manager) storeWeave(name string, w WeaveSettings) error {
	return m.st.WriteJSON(weaveFile(name), w, 0o600)
}
