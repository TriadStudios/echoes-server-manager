package instances

// Log retention.
//
// The logs of a game server hold what its players did and said: the server
// log and the console output can name players and their Steam ids, and the
// game's chat log holds every message with its sender. ESM keeps
// them no longer than log_retention_days (config.Config.LogRetention,
// default 90): it deletes every regular file in an instance's log
// locations whose last change is older than that, once when the service
// starts and then every LogSweepInterval (an hour).
//
// The log locations of an instance, below instances/<name>/:
//
//	logs/                 the server log (-abslog), the one of the start
//	                      before, the engine's backups of either, and the
//	                      ones set aside (.unsafe; see setAsideOutput)
//	data/Saved/Logs/      the engine's log folder, the game's chat log
//	                      (Chat/chat-YYYY-MM-DD.log) among it
//	data/Saved/Crashes/   crash reports, each with a copy of the server log
//	data/Saved/Reports/   problem reports the game filed, each with the
//	                      end of the log and the player's Steam id
//	console.log, console.previous.log and the same with .unsafe
//	                      the server's stdout and stderr (on Linux a copy
//	                      of its log), by name: nothing else in the
//	                      instance folder is looked at
//
// Nothing else is touched: not the saves, backups, builds, settings,
// secrets or the run folder, nor ESM's audit log. Folders are never
// removed. Links are never followed and never removed: a log location that
// is a link, or has a link or anything but a folder on the way to it, is
// skipped and named in the service log, a link inside one is left alone,
// and an instance folder that is a link is not swept at all (nor is any,
// with a warning, when the instances folder itself is not a plain folder).
//
// That holds while the folders change under a sweep too. Every log location
// is reached from the ESM root one folder at a time: each folder is looked
// at (Lstat) in the folder before it, opened from a handle on that folder,
// and compared with what was looked at (store.OpenDir; the folders below a
// location the same way, store.OpenSubdir). No path of more than one
// element is resolved, so every folder a sweep opens is the real folder
// it looked at in the folder it held, whenever a link is put there: one
// there when its folder is looked at is skipped; one put there between
// the look and the opening is refused, unless it leads back to the very
// folder that was looked at (moved aside), which is then the folder
// opened (os.Root follows a link that stays inside the folder held and
// refuses one that leaves it); and one put there later is not used, as
// the sweep goes on in the folder it holds. Every file is removed through
// a handle on its own folder after a last look right before the removal:
// one that is no longer the same regular file with the same size and last
// change is left (store.RemoveRegular). On Linux the removal itself cannot
// remove a folder.
//
// What is left, all of it the doing of a process of the ESM account (the
// game servers run as that account, and it could delete those files
// itself): a real folder moved to a log location is swept like the one
// that was there, and a folder moved away after the sweep passed it is
// still swept under its new name; an old log file replaced by another file
// or a link in the moment between the last look and the removal has that
// removed instead (a link itself, not what it points to), never a folder
// (on Linux; elsewhere an empty one put there in that moment, see
// store.RemoveRegular) and never an entry of another folder.
//
// A file is judged by its last change (its modification time) alone. A
// file that is being written is new by that measure, so a live log is left
// alone as long as the server wrote to it within the retention; one that
// has been silent for longer is deleted like any other, and on Linux the
// server then goes on writing to a file that no longer has a name (gone
// with the server's next start). A file's first lines are older than its
// last change by the time it spans (a chat file one UTC day, a server log
// or console output one start), and a server log or console output keeps
// its last change when the next start renames it to *.previous.log: a line
// is kept up to the retention plus the time its file was written to.
// Instance folders that ESM did not load (an unreadable instance.json) are
// swept too: their logs are as old as anyone's.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/audit"
	"github.com/TriadStudios/echoes-server-manager/internal/gameserver"
	"github.com/TriadStudios/echoes-server-manager/internal/store"
)

// DefaultLogSweepInterval is how often the log locations are swept when
// Options.LogSweepInterval is not set.
const DefaultLogSweepInterval = time.Hour

// maxLogDepth bounds how deep below a log folder a sweep goes.
const maxLogDepth = 16

// logFolders returns the log folders of an instance, root-relative.
func logFolders(name string) []string {
	return []string{
		instDir(name) + "/logs",
		dataDir(name) + "/" + gameserver.LogDirRel,
		dataDir(name) + "/" + gameserver.CrashDirRel,
		dataDir(name) + "/" + gameserver.ReportDirRel,
	}
}

// consoleNames are the files in the instance folder itself that hold the
// console output: the current one, the one of the start before, and both
// set aside.
var consoleNames = []string{
	"console.log", "console.previous.log",
	"console.log" + unsafeSuffix, "console.previous.log" + unsafeSuffix,
}

// LogSweep is what one sweep did with the logs of one instance.
type LogSweep struct {
	Instance string
	// Files were deleted, Bytes is their size.
	Files int
	Bytes int64
	// Failed counts old files that could not be deleted and folders that
	// could not be read; Err is the first of those errors.
	Failed int
	Err    error
	// Busy says that a life-cycle operation held the instance: it was not
	// swept, and the next sweep tries again.
	Busy bool
	// Skipped are the log locations that were left alone because they are
	// not plain folders (a link, or a link on the way).
	Skipped []string
}

func (r *LogSweep) fail(err error) {
	r.Failed++
	if r.Err == nil {
		r.Err = err
	}
}

// logSweepLoop sweeps the log locations at once and then every
// LogSweepInterval until the manager closes.
func (m *Manager) logSweepLoop() {
	defer m.wg.Done()
	m.retainLogs(true)
	t := time.NewTicker(m.opts.LogSweepInterval)
	defer t.Stop()
	for {
		select {
		case <-m.quit:
			return
		case <-t.C:
			m.retainLogs(false)
		}
	}
}

// retainLogs runs one sweep with log_retention_days and reports it.
//
//   - Each instance that had files deleted gets a line in the service log
//     and an audit entry by the system.
//   - A failure (an old file that could not be deleted, a folder that could
//     not be read) and a skipped log location (not a plain folder) are
//     warned about, and a failure written to the audit log, when they first
//     show and whenever they change; while they stay the same, later sweeps
//     note them at debug level only, so a file that cannot be deleted does
//     not fill the logs every hour.
//   - A summary line ends every sweep: at info level for the first sweep
//     after the start and for a sweep that deleted something or had a new
//     problem, at debug level otherwise.
func (m *Manager) retainLogs(first bool) []LogSweep {
	keep := m.cfg.LogRetention()
	if keep <= 0 {
		if first {
			m.log.Info("log retention is off: the logs of game servers are kept for ever (log_retention_days is 0)")
		}
		return nil
	}
	days := int(keep / (24 * time.Hour))
	results := m.sweepLogs(m.opts.Now(), keep)
	m.logSweepMu.Lock()
	defer m.logSweepMu.Unlock()
	notes := map[string]string{}
	var files, failed, busy int
	var bytes int64
	news := false
	for _, r := range results {
		files += r.Files
		bytes += r.Bytes
		failed += r.Failed
		if r.Busy {
			busy++
			m.log.Debug("log retention: instance busy, swept at the next sweep", "instance", r.Instance)
		}
		var failure string
		if r.Failed > 0 {
			failure = fmt.Sprintf("%d could not be deleted or read: %v", r.Failed, r.Err)
		}
		note := failure + "\x00" + strings.Join(r.Skipped, "\x00")
		if r.Failed > 0 || len(r.Skipped) > 0 {
			notes[r.Instance] = note
		}
		changed := (r.Failed > 0 || len(r.Skipped) > 0) && m.logSweepNotes[r.Instance] != note
		news = news || changed
		lvl := slog.LevelDebug
		if changed {
			lvl = slog.LevelWarn
		}
		for _, sk := range r.Skipped {
			m.log.Log(context.Background(), lvl, "log retention: a log location is not a plain folder and is not swept; its old logs stay",
				"instance", r.Instance, "path", sk)
		}
		if r.Failed > 0 {
			m.log.Log(context.Background(), lvl, "log retention: old logs could not all be deleted", "instance", r.Instance,
				"failed", r.Failed, "err", r.Err, "retention_days", days)
		}
		if r.Files > 0 {
			m.log.Info("old logs deleted", "instance", r.Instance, "files", r.Files, "bytes", r.Bytes, "retention_days", days)
		}
		if r.Files > 0 || (r.Failed > 0 && changed) {
			m.auditLogSweep(r, failure, days)
		}
	}
	m.logSweepNotes = notes
	lvl := slog.LevelDebug
	if first || files > 0 || news {
		lvl = slog.LevelInfo
	}
	m.log.Log(context.Background(), lvl, "log retention sweep", "retention_days", days, "instances", len(results),
		"files_deleted", files, "bytes_deleted", bytes, "failed", failed, "busy", busy)
	return results
}

// auditLogSweep writes the audit entry of one instance's sweep; failure
// says what failed ("" for nothing).
func (m *Manager) auditLogSweep(r LogSweep, failure string, days int) {
	if m.opts.Audit == nil {
		return
	}
	e := audit.Entry{Actor: audit.Actor{Kind: audit.ActorSystem, ID: "log-retention"}, Action: "instance.logs.prune",
		Target: fmt.Sprintf("%s: %d files, %d bytes, older than %d days", r.Instance, r.Files, r.Bytes, days),
		OK:     failure == "", Error: failure}
	if err := m.opts.Audit.Append(e); err != nil {
		m.log.Error("cannot write the audit log", "err", err)
	}
}

// sweepLogs deletes, for every instance folder, the files in its log
// locations whose last change is before now-keep, and returns what it did
// per instance folder, by name. keep <= 0 deletes nothing. A loaded
// instance is swept only while no life-cycle operation holds it (so a
// start never renames a log under the sweep); otherwise its result is
// Busy. It stops early when the manager closes.
func (m *Manager) sweepLogs(now time.Time, keep time.Duration) []LogSweep {
	if keep <= 0 {
		return nil
	}
	cutoff := now.Add(-keep)
	// The instances folder is listed, and each instance folder looked at,
	// through a handle on it: no path of more than one element is
	// resolved here (store.OpenDir walks the log locations the same way).
	dir, err := m.st.OpenDir(instancesDir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			m.log.Warn("log retention: cannot list the instances folder", "err", err)
		}
		return nil
	}
	defer dir.Close()
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		m.log.Warn("log retention: cannot list the instances folder", "err", err)
		return nil
	}
	var out []LogSweep
	for _, e := range entries {
		if m.quitting() {
			break
		}
		name := e.Name()
		if !ValidName(name) {
			continue
		}
		fi, err := dir.Lstat(name)
		switch {
		case err != nil:
		case fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0:
			// An instance folder that is a link is never followed.
			out = append(out, LogSweep{Instance: name, Skipped: []string{instDir(name)}})
		case fi.IsDir():
			out = append(out, m.sweepInstance(name, cutoff))
		}
	}
	return out
}

// sweepInstance sweeps the log locations of the instance folder name.
func (m *Manager) sweepInstance(name string, cutoff time.Time) LogSweep {
	res := LogSweep{Instance: name}
	if in := m.lookup(name); in != nil {
		if !in.op.TryLock() {
			res.Busy = true
			return res
		}
		defer in.op.Unlock()
		if m.lookup(name) != in {
			return res // deleted meanwhile
		}
	}
	for _, dir := range logFolders(name) {
		r, ok := m.openLogDir(dir, &res)
		if !ok {
			continue
		}
		m.sweepTree(r, cutoff, 0, &res)
		r.Close()
	}
	if r, ok := m.openLogDir(instDir(name), &res); ok {
		for _, f := range consoleNames {
			m.sweepFile(r, f, cutoff, &res)
		}
		r.Close()
	}
	return res
}

// openLogDir opens a log location through the store: nothing when it does
// not exist, and a skip when it, or anything on the way to it, is not a
// plain folder.
func (m *Manager) openLogDir(rel string, res *LogSweep) (*os.Root, bool) {
	r, err := m.st.OpenDir(rel)
	switch {
	case err == nil:
		return r, true
	case errors.Is(err, fs.ErrNotExist):
	case errors.Is(err, store.ErrNotPlainDir):
		res.Skipped = append(res.Skipped, rel)
	default:
		res.fail(err)
	}
	return nil, false
}

// sweepTree deletes the old regular files in the folder r and, up to
// maxLogDepth, in the folders below it. Links are neither followed nor
// deleted; folders are never deleted.
func (m *Manager) sweepTree(r *os.Root, cutoff time.Time, depth int, res *LogSweep) {
	entries, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		res.fail(err)
		return
	}
	for _, e := range entries {
		if m.quitting() {
			return
		}
		fi, err := r.Lstat(e.Name())
		switch {
		case err != nil:
			if !errors.Is(err, fs.ErrNotExist) {
				res.fail(err)
			}
		case fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0:
			// A link (or a junction): left alone.
		case fi.IsDir():
			if depth+1 >= maxLogDepth {
				continue
			}
			sub, err := store.OpenSubdir(r, e.Name(), fi)
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					res.fail(err)
				}
				continue
			}
			m.sweepTree(sub, cutoff, depth+1, res)
			sub.Close()
		default:
			m.removeOld(r, e.Name(), fi, cutoff, res)
		}
	}
}

// sweepFile deletes the file name in the folder r when it is a regular
// file older than cutoff.
func (m *Manager) sweepFile(r *os.Root, name string, cutoff time.Time, res *LogSweep) {
	fi, err := r.Lstat(name)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			res.fail(err)
		}
		return
	}
	m.removeOld(r, name, fi, cutoff, res)
}

// removeOld deletes the entry name of the folder r, whose Lstat is fi,
// when it is a regular file whose last change is before cutoff. An entry
// that is gone, or is no longer that file, by the time it is removed is
// left to the next sweep.
func (m *Manager) removeOld(r *os.Root, name string, fi fs.FileInfo, cutoff time.Time, res *LogSweep) {
	if !fi.Mode().IsRegular() || !fi.ModTime().Before(cutoff) {
		return
	}
	if err := store.RemoveRegular(r, name, fi); err != nil {
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, store.ErrChanged) {
			res.fail(err)
		}
		return
	}
	res.Files++
	res.Bytes += fi.Size()
}

// quitting reports whether the manager is closing.
func (m *Manager) quitting() bool {
	select {
	case <-m.quit:
		return true
	default:
		return false
	}
}
