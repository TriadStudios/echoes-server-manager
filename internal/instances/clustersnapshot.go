package instances

// Snapshots of the Weave Data folders of clusters.
//
// The folder a cluster's servers share (<root>/clusters/<cluster id>, see
// weave.go) holds what players uploaded and have not downloaded yet, the
// characters on their way between servers, the ledger of every move and the
// cluster's signing key. It belongs to no instance, so no instance backup
// holds it. Once a day ESM puts a copy of each one that is in use (a cluster
// of which an instance has Weave Data on) into
// backups/_clusters/<cluster id>/<snapshot id>/: cluster.tar.gz, the folder
// as a gzip-compressed tar archive, and meta.json. "_clusters" can never be
// the name of an instance, whose backups sit beside it. A snapshot is kept
// for cluster_snapshot_days (14 by default); the newest of each cluster stays
// whatever its age, so a cluster that is no longer in use keeps its last
// one.
//
// A snapshot is NEVER put back by ESM, and there is no way to put a whole
// one back: the folder holds entries that were downloaded since, so putting
// it back would hand them out again (the game's CLUSTER-TRANSFER.md calls
// that a dupe path). An admin who needs one entry back takes it out of the
// archive by hand, puts it where the game's admin guide says, and gives it
// back in the game with "Durinn.Cluster restore <entry>", which checks the
// ledger first. Nor can a snapshot be downloaded through ESM: it holds the
// cluster's signing key (cluster.key), which must stay on the box. It is
// listed (Manager.ClusterSnapshots) and nothing more.
//
// The copy is taken while the servers run, file by file, so it is not one
// moment of the folder: a file the game replaces while it is copied is
// either the one before or the one after (the game writes each file whole,
// to a new name it then renames). A file that shrinks while it is copied is
// padded and named in the snapshot's changed list. Links and anything that
// is neither a file nor a folder are left out and named in its skipped
// list; so is a folder deeper than maxSnapshotDepth.

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/store"
)

// clusterSnapshotsDir is where the snapshots of the clusters' folders are
// kept, beside the backups of the instances.
const clusterSnapshotsDir = backupsDir + "/_clusters"

// ClusterSnapshotEvery is how often a cluster's folder is copied.
const ClusterSnapshotEvery = 24 * time.Hour

// DefaultClusterSnapshotInterval is how often ESM looks whether a snapshot
// is due when Options.ClusterSnapshotInterval is not set. A snapshot that
// failed is tried again at the next look.
const DefaultClusterSnapshotInterval = time.Hour

// clusterSnapshotReason is the reason part of a snapshot's id.
const clusterSnapshotReason = "daily"

// clusterArchive is the archive file inside a snapshot's folder.
const clusterArchive = "cluster.tar.gz"

// maxSnapshotDepth bounds how deep below a cluster's folder a snapshot
// goes.
const maxSnapshotDepth = 16

// maxSnapshotNotes bounds the skipped and changed lists of a snapshot.
const maxSnapshotNotes = 100

// ClusterSnapshot describes one snapshot of a cluster's folder:
// backups/_clusters/<cluster>/<id>/meta.json.
type ClusterSnapshot struct {
	ID      string    `json:"id"`
	Cluster string    `json:"cluster"`
	Created time.Time `json:"created"`
	// Files is how many files the archive holds, DataBytes their size, and
	// SizeBytes the size of the archive.
	Files     int   `json:"files"`
	DataBytes int64 `json:"data_bytes"`
	SizeBytes int64 `json:"size_bytes"`
	// Skipped are the entries (slash paths inside the cluster's folder)
	// that were left out: links, entries that are neither a file nor a
	// folder, folders too deep, and files that could not be read. Changed
	// are the files that shrank while they were copied. Each holds at most
	// maxSnapshotNotes.
	Skipped []string `json:"skipped,omitempty"`
	Changed []string `json:"changed,omitempty"`
}

// clusterSnapshotDir is the folder of one snapshot.
func clusterSnapshotDir(cluster, id string) string {
	return clusterSnapshotsDir + "/" + cluster + "/" + id
}

// ValidClusterID reports whether id has the form of a cluster id.
func ValidClusterID(id string) bool { return clusterRe.MatchString(id) }

// clusterSnapshotFirstLook is how long after the start of ESM it first
// looks whether a snapshot is due (or after ClusterSnapshotInterval, when
// that is shorter): not at once, so that the servers ESM starts with it
// have made their folders, and so that a manager that runs for moments
// only (a test) never takes one by itself.
const clusterSnapshotFirstLook = 5 * time.Minute

// clusterSnapshotLoop looks whether snapshots are due a while after the
// start (clusterSnapshotFirstLook) and then every ClusterSnapshotInterval
// until the manager closes. Only it takes and prunes snapshots, so no two
// passes ever run at once.
func (m *Manager) clusterSnapshotLoop() {
	defer m.wg.Done()
	first := time.NewTimer(min(clusterSnapshotFirstLook, m.opts.ClusterSnapshotInterval))
	defer first.Stop()
	select {
	case <-m.quit:
		return
	case <-first.C:
		m.snapshotClusters(m.opts.Now())
	}
	t := time.NewTicker(m.opts.ClusterSnapshotInterval)
	defer t.Stop()
	for {
		select {
		case <-m.quit:
			return
		case <-t.C:
			m.snapshotClusters(m.opts.Now())
		}
	}
}

// weaveClusters are the clusters in use: those of which an instance has
// Weave Data on, sorted.
func (m *Manager) weaveClusters() []string {
	var out []string
	for _, in := range m.all() {
		in.mu.Lock()
		c, on := in.cfg.Cluster, in.cfg.Weave.WeaveData
		in.mu.Unlock()
		if on && c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

// snapshotClusters takes a snapshot of each cluster in use whose folder
// exists and whose newest snapshot is ClusterSnapshotEvery old or more (or
// is dated after now: the clock went back), then deletes the snapshots
// older than cluster_snapshot_days. It returns the snapshots it took.
// Failures are logged; the next look tries again.
func (m *Manager) snapshotClusters(now time.Time) []ClusterSnapshot {
	var made []ClusterSnapshot
	for _, c := range m.weaveClusters() {
		if m.quitting() {
			return made
		}
		if !m.st.Exists(clusterDir(c)) {
			continue // no server of it has started with Weave Data yet
		}
		list, err := m.listClusterSnapshots(c)
		if err != nil {
			m.log.Warn("cannot list the snapshots of a cluster's Weave Data folder", "cluster", c, "err", err)
			continue
		}
		if len(list) > 0 && now.Sub(list[0].Created) < ClusterSnapshotEvery && !list[0].Created.After(now) {
			continue
		}
		s, err := m.snapshotCluster(c, now)
		if err != nil {
			m.log.Warn("snapshot of a cluster's Weave Data folder failed; it is tried again within the hour", "cluster", c, "err", err)
			continue
		}
		m.log.Info("snapshot of a cluster's Weave Data folder taken", "cluster", c, "snapshot", s.ID, "files", s.Files,
			"bytes", s.SizeBytes, "skipped", len(s.Skipped), "changed", len(s.Changed))
		made = append(made, s)
	}
	m.pruneClusterSnapshots(now)
	return made
}

// newClusterSnapshotID is "<UTC time>-daily", with "-2", "-3"... when a
// snapshot of that second exists.
func (m *Manager) newClusterSnapshotID(cluster string, now time.Time) string {
	base := now.UTC().Format("20060102T150405Z") + "-" + clusterSnapshotReason
	id := base
	for i := 2; m.st.Exists(clusterSnapshotDir(cluster, id)) || m.st.Exists(clusterSnapshotsDir+"/"+cluster+"/.tmp-"+id); i++ {
		id = base + "-" + strconv.Itoa(i)
	}
	return id
}

// snapshotCluster copies the folder of cluster into a new snapshot: it is
// written into a ".tmp-" folder and renamed into place once whole, so a
// snapshot that is listed is complete.
func (m *Manager) snapshotCluster(cluster string, now time.Time) (ClusterSnapshot, error) {
	id := m.newClusterSnapshotID(cluster, now)
	tmp := clusterSnapshotsDir + "/" + cluster + "/.tmp-" + id
	s := ClusterSnapshot{ID: id, Cluster: cluster, Created: now.UTC()}
	err := m.writeClusterArchive(tmp+"/"+clusterArchive, cluster, &s)
	if err == nil {
		var fi fs.FileInfo
		if fi, err = m.st.Stat(tmp + "/" + clusterArchive); err == nil {
			s.SizeBytes = fi.Size()
			err = m.st.WriteJSON(tmp+"/meta.json", s, 0o600)
		}
	}
	if err == nil {
		err = m.st.Rename(tmp, clusterSnapshotDir(cluster, id))
	}
	if err != nil {
		m.st.RemoveAll(tmp)
		return ClusterSnapshot{}, err
	}
	return s, nil
}

// writeClusterArchive writes the folder of cluster as a gzip-compressed tar
// archive to the root-relative file rel, whose entries are inside one
// folder named after the cluster, and counts what it holds into s.
func (m *Manager) writeClusterArchive(rel, cluster string, s *ClusterSnapshot) error {
	src, err := m.st.OpenDir(clusterDir(cluster))
	if err != nil {
		return err
	}
	defer src.Close()
	f, err := m.st.Create(rel, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if err := m.tarTree(tw, src, cluster, "", 0, s); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

// note adds an entry to a list of a snapshot, up to maxSnapshotNotes.
func note(list *[]string, entry string) {
	if len(*list) < maxSnapshotNotes {
		*list = append(*list, entry)
	}
}

// tarTree adds the folder r, which is at the slash path rel inside the
// cluster's folder ("" for the folder itself), to tw under top/rel. Links
// are never followed: a folder is opened only as the plain folder that was
// looked at (store.OpenSubdir), and a file only when the file opened is the
// one looked at.
func (m *Manager) tarTree(tw *tar.Writer, r *os.Root, top, rel string, depth int, s *ClusterSnapshot) error {
	entries, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if m.quitting() {
			return errors.New("ESM is stopping")
		}
		name := e.Name()
		inside := path.Join(rel, name)
		fi, err := r.Lstat(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue // gone since the folder was read
		case err != nil:
			return err
		case fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 || !fi.IsDir() && !fi.Mode().IsRegular():
			note(&s.Skipped, inside)
		case fi.IsDir():
			if depth+1 >= maxSnapshotDepth {
				note(&s.Skipped, inside+"/")
				continue
			}
			sub, err := store.OpenSubdir(r, name, fi)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				note(&s.Skipped, inside+"/")
				continue
			}
			hdr := &tar.Header{Typeflag: tar.TypeDir, Name: top + "/" + inside + "/", Mode: 0o700, ModTime: fi.ModTime().UTC().Truncate(time.Second)}
			if err = tw.WriteHeader(hdr); err == nil {
				err = m.tarTree(tw, sub, top, inside, depth+1, s)
			}
			sub.Close()
			if err != nil {
				return err
			}
		default:
			if err := m.tarFile(tw, r, name, fi, top+"/"+inside, inside, s); err != nil {
				return err
			}
		}
	}
	return nil
}

// tarFile adds the regular file name of r, whose Lstat is want, to tw as
// entry. A file that is gone, or is no longer that file, by the time it is
// opened is left out (gone) or skipped (another); one that shrinks while it
// is copied is padded with zeros to the size it had and named in Changed.
// Only an error of the archive itself is returned.
func (m *Manager) tarFile(tw *tar.Writer, r *os.Root, name string, want fs.FileInfo, entry, inside string, s *ClusterSnapshot) error {
	f, err := r.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		note(&s.Skipped, inside)
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, want) {
		note(&s.Skipped, inside)
		return nil
	}
	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: entry, Mode: 0o600, Size: fi.Size(), ModTime: fi.ModTime().UTC().Truncate(time.Second)}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	src := &readOf{r: f}
	n, err := io.CopyN(tw, src, fi.Size())
	if err != nil && src.err == nil {
		return err // the archive could not be written
	}
	if n < fi.Size() {
		if _, err := io.CopyN(tw, zeros{}, fi.Size()-n); err != nil {
			return err
		}
		note(&s.Changed, inside)
	}
	s.Files++
	s.DataBytes += fi.Size()
	return nil
}

// readOf reads r and keeps its error, so that a copy can tell a file that
// could not be read to its end (it changed, and is padded) from an archive
// that could not be written (the snapshot fails).
type readOf struct {
	r   io.Reader
	err error
}

func (o *readOf) Read(p []byte) (int, error) {
	n, err := o.r.Read(p)
	if err != nil {
		o.err = err
	}
	return n, err
}

// zeros reads as an endless run of zero bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// ClusterSnapshotDays is cluster_snapshot_days: how many days a snapshot
// is kept.
func (m *Manager) ClusterSnapshotDays() int {
	return int(m.cfg.ClusterSnapshotKeep() / (24 * time.Hour))
}

// ClusterSnapshots lists the snapshots of the folder of cluster, or of every
// cluster for "", newest first. Snapshots are kept by cluster id, so those
// of a cluster no instance names any more are still listed.
func (m *Manager) ClusterSnapshots(cluster string) ([]ClusterSnapshot, error) {
	if cluster != "" {
		if !ValidClusterID(cluster) {
			return nil, invalid("cluster", "must match %s", clusterRe)
		}
		return m.listClusterSnapshots(cluster)
	}
	entries, err := m.st.ReadDir(clusterSnapshotsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return []ClusterSnapshot{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []ClusterSnapshot{}
	for _, e := range entries {
		if !e.IsDir() || !ValidClusterID(e.Name()) {
			continue
		}
		list, err := m.listClusterSnapshots(e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, list...)
	}
	sortSnapshots(out)
	return out, nil
}

// sortSnapshots sorts snapshots newest first.
func sortSnapshots(list []ClusterSnapshot) {
	sort.SliceStable(list, func(i, j int) bool {
		if !list[i].Created.Equal(list[j].Created) {
			return list[i].Created.After(list[j].Created)
		}
		if list[i].Cluster != list[j].Cluster {
			return list[i].Cluster < list[j].Cluster
		}
		return list[i].ID > list[j].ID
	})
}

// listClusterSnapshots lists the complete snapshots of one cluster, newest
// first: a folder without a readable meta.json is not one.
func (m *Manager) listClusterSnapshots(cluster string) ([]ClusterSnapshot, error) {
	entries, err := m.st.ReadDir(clusterSnapshotsDir + "/" + cluster)
	if errors.Is(err, fs.ErrNotExist) {
		return []ClusterSnapshot{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []ClusterSnapshot{}
	for _, e := range entries {
		if !e.IsDir() || !ValidBackupID(e.Name()) {
			continue
		}
		var s ClusterSnapshot
		if err := m.st.ReadJSON(clusterSnapshotDir(cluster, e.Name())+"/meta.json", &s); err != nil {
			continue
		}
		s.ID, s.Cluster = e.Name(), cluster
		out = append(out, s)
	}
	sortSnapshots(out)
	return out, nil
}

// pruneClusterSnapshots deletes, for every cluster that has snapshots, the
// ones created before now less cluster_snapshot_days, all but the newest,
// and what an unfinished snapshot left (a ".tmp-" folder; snapshots are
// only taken by snapshotClusters, so none is being written).
func (m *Manager) pruneClusterSnapshots(now time.Time) {
	cutoff := now.Add(-m.cfg.ClusterSnapshotKeep())
	entries, err := m.st.ReadDir(clusterSnapshotsDir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			m.log.Warn("cannot read the snapshots of the clusters' Weave Data folders", "err", err)
		}
		return
	}
	for _, e := range entries {
		c := e.Name()
		if !e.IsDir() || !ValidClusterID(c) {
			continue
		}
		dirs, err := m.st.ReadDir(clusterSnapshotsDir + "/" + c)
		if err != nil {
			m.log.Warn("cannot read the snapshots of a cluster's Weave Data folder", "cluster", c, "err", err)
			continue
		}
		for _, d := range dirs {
			if d.IsDir() && strings.HasPrefix(d.Name(), ".tmp-") && ValidBackupID(strings.TrimPrefix(d.Name(), ".tmp-")) {
				if err := m.st.RemoveAll(clusterSnapshotsDir + "/" + c + "/" + d.Name()); err != nil {
					m.log.Warn("cannot delete an unfinished snapshot of a cluster's Weave Data folder", "cluster", c, "folder", d.Name(), "err", err)
				}
			}
		}
		list, err := m.listClusterSnapshots(c)
		if err != nil {
			continue
		}
		for i, s := range list {
			if i == 0 || !s.Created.Before(cutoff) {
				continue
			}
			if err := m.st.RemoveAll(clusterSnapshotDir(c, s.ID)); err != nil {
				m.log.Warn("cannot delete an old snapshot of a cluster's Weave Data folder", "cluster", c, "snapshot", s.ID, "err", err)
				continue
			}
			m.log.Info("old snapshot of a cluster's Weave Data folder deleted", "cluster", c, "snapshot", s.ID,
				"created", s.Created.Format(time.RFC3339), "keep_days", m.ClusterSnapshotDays())
		}
	}
}
