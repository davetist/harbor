package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"harbor/internal/backup"
	"harbor/internal/database"
	"harbor/internal/model"
	"harbor/internal/pier"
	vr "harbor/internal/runtime"
	"harbor/internal/supervisor"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

var errCompactOffline = errors.New("Stop the ship in Harbor before compacting its event database")

const compactSyncFailure = "Database replaced but directory sync failed. Verify the pier before starting."

var errChanged = errors.New("The pier or compact copy changed during verification. The original database was preserved")

func canCompact(ship model.Ship) bool {
	return ship.State == "stopped" && !ship.DesiredRunning && !ship.RecoveryBlocked && ship.PierDeletionIdentity == ""
}

// Compact only the newest complete epoch. Older epochs, the loom and the
// root metadata environment are never replaced. Require a deliberate Stop
// so neither interruption nor a failed inspection can cause an auto-boot.
func (e *Executor) compact(ctx context.Context, j *model.Job, backups string) error {
	ship, err := e.store.GetShip(ctx, j.ShipID)
	if err != nil {
		return err
	}
	if j.Trigger != "manual" || j.PriorRunning || !canCompact(ship) {
		return errCompactOffline
	}
	if ship.RuntimeVersion != "Vere "+vr.StableVersion {
		return errors.New("compaction requires the supported Vere runtime")
	}
	tools, cleanup, err := database.PrepareTools()
	if err != nil {
		return err
	}
	defer cleanup()
	if err = e.supervisor.ValidatePier(ship, false); err != nil {
		return err
	}
	if _, err = pier.Inspect(ship.PierPath); err != nil {
		return err
	}
	release, err := pier.Guard(ship.PierPath)
	if err != nil {
		return errors.New("pier already in use")
	}
	defer release()
	unlock, err := pier.ExcludeWriter(ship.PierPath)
	if err != nil {
		return errors.New("could not exclude a pier writer")
	}
	defer unlock()
	dir, err := database.Latest(ship.PierPath)
	if err != nil {
		return err
	}
	clientLock, err := database.ExcludeClients(filepath.Join(dir, "lock.mdb"))
	if err != nil {
		return err
	}
	defer clientLock.Close()
	source := filepath.Join(dir, "data.mdb")
	stats, err := database.Read(source)
	if err != nil {
		return err
	}
	if stats.Unused == 0 {
		return errors.New("No unused database pages to compact")
	}
	if path, err := filepath.Rel(ship.PierPath, backups); err != nil || path == "." || filepath.IsLocal(path) {
		return errors.New("Recovery exports must be outside the pier")
	}
	if err = os.MkdirAll(backups, 0700); err != nil {
		return errors.New("Recovery archive directory unavailable")
	}
	if err = pier.TrustedDirectory(backups); err != nil {
		return err
	}
	original, err := inventory(ship.PierPath)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(ship.PierPath, source)
	if err != nil || original[rel] == nil || original[rel].Size() != stats.Bytes {
		return errChanged
	}
	size := stats.Bytes - stats.Unused
	for name, info := range original {
		if name != rel && !info.IsDir() {
			size += info.Size()
		}
		if size < 0 || size > backup.MaxExtractedBytes {
			return errors.New("compacted pier exceeds the recovery archive limit")
		}
	}
	// Room for staging, an independent Vere inspection and a worst-case
	// uncompressed archive, including space for metadata and filesystem work.
	if size <= 0 || size > backup.MaxExtractedBytes {
		return errors.New("invalid compacted pier size")
	}
	if err = recoverySpace(ship.PierPath, uint64(size)*2+512<<20); err != nil {
		return err
	}
	if err = recoverySpace(backups, uint64(size)+512<<20); err != nil {
		return err
	}
	stage, err := pier.NewTempDir(filepath.Dir(ship.PierPath), ".harbor-compact-")
	if err != nil {
		return errors.New("could not create private compaction workspace")
	}
	defer stage.Close()
	// mdb_copy and mdb_dump open read-only. Point them to a private view
	// with its own lock.mdb, never Vere's possibly incompatible mutex ABI.
	view := filepath.Join(stage.Path, "input")
	if err = os.Mkdir(view, 0700); err != nil {
		return err
	}
	if err = os.Symlink(source, filepath.Join(view, "data.mdb")); err != nil {
		return err
	}
	staged := ship
	staged.PierPath = filepath.Join(stage.Path, "pier")
	output := filepath.Join(staged.PierPath, rel)
	if err = os.MkdirAll(filepath.Dir(output), 0700); err != nil {
		return err
	}
	if err = e.phase(ctx, j, "compacting"); err != nil {
		return err
	}
	if err = e.runReader(ctx, j, tools.Copy, io.Discard, "-c", view, filepath.Dir(output)); err != nil {
		return err
	}
	got, err := database.Read(output)
	if err != nil || got.Bytes >= stats.Bytes || got.Events != stats.Events || got.Metadata != stats.Metadata {
		return errors.New("compact copy did not shrink or its catalog differs")
	}
	if err = e.phase(ctx, j, "verifying"); err != nil {
		return err
	}
	if err = e.compareRecords(ctx, j, tools, view, filepath.Dir(output), stats); err != nil {
		return err
	}
	if err = os.Chmod(output, original[rel].Mode().Perm()); err != nil {
		return err
	}
	verified, err := vr.FileDigest(output)
	if err != nil {
		return err
	}
	if err = stageRest(ship.PierPath, staged.PierPath, rel, original); err != nil {
		return err
	}
	if err = e.verifyOffline(ctx, staged, j.ID); err != nil {
		return err
	}
	if digest, err := vr.FileDigest(output); err != nil || digest != verified {
		return errChanged
	}
	if err = recoverySpace(backups, uint64(size)+512<<20); err != nil {
		return err
	}
	if err = e.takeFullBackup(ctx, j, staged, backups); err != nil {
		return fmt.Errorf("recovery archive failed: %w", err)
	}
	if err = syncPath(backups); err != nil {
		return err
	}
	if err = e.phase(ctx, j, "publishing"); err != nil {
		return err
	}
	current, err := e.store.GetShip(ctx, j.ShipID)
	if err != nil || !canCompact(current) || current.PierPath != ship.PierPath {
		return errChanged
	}
	if err = e.supervisor.ValidatePier(current, false); err != nil {
		return errChanged
	}
	if err = pier.VerifyRegistered(staged.PierPath, false); err != nil {
		return errChanged
	}
	if digest, err := vr.FileDigest(output); err != nil || digest != verified {
		return errChanged
	}
	if lockStat, err := clientLock.Stat(); err != nil {
		return errChanged
	} else if named, err := os.Lstat(clientLock.Name()); err != nil || !os.SameFile(lockStat, named) {
		return errChanged
	}
	if err = syncPath(output); err != nil {
		return err
	}
	if !unchanged(ship.PierPath, original) {
		return errChanged
	}
	// Single same-volume commit point. A crash leaves either the original or
	// the verified equivalent. The independent archive is already durable.
	if err = os.Rename(output, source); err != nil {
		return errors.New("atomic replacement failed; original database preserved")
	}
	if err = syncPath(dir); err != nil {
		ship.RecoveryBlocked = true
		ship.RecoveryBlockReason = compactSyncFailure
		return errors.Join(errors.New(ship.RecoveryBlockReason), e.store.PutShip(ctx, ship))
	}
	j.Result = fmt.Sprintf("Compacted %d events and saved %.1f MiB. Recovery export verified. Ship remains stopped.", got.Events, float64(stats.Bytes-got.Bytes)/(1<<20))
	if updated, err := database.Inspect(ship.PierPath, false); err == nil {
		missed, _ := e.store.MissedMaintenance(ctx, ship.ID)
		_, _ = e.store.Observe(ctx, ship.ID, updated, missed)
	}
	if err = stage.Close(); err != nil {
		return errors.New("Database compacted. Temporary files require manual review.")
	}
	return nil
}

func (e *Executor) compareRecords(ctx context.Context, j *model.Job, tools database.Tools, view, candidate string, stats database.Sample) error {
	// Hash the full ordered, hex-encoded dump. Count the key/value pairs
	// independently so two partial dumps cannot compare equal.
	for _, table := range []struct {
		name  string
		count uint64
	}{{"META", stats.Metadata}, {"EVENTS", stats.Events}} {
		var expected []byte
		for _, path := range []string{view, candidate} {
			hash := sha256.New()
			counter := &dumpCounter{start: true}
			if err := e.runReader(ctx, j, tools.Dump, io.MultiWriter(hash, counter), "-s", table.name, path); err != nil {
				return err
			}
			if !counter.start || counter.lines != 2*table.count || !counter.complete {
				return errors.New("incomplete database dump")
			}
			if expected != nil && !bytes.Equal(hash.Sum(nil), expected) {
				return errors.New("database records changed during compaction")
			}
			expected = hash.Sum(nil)
		}
	}
	return nil
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// Keep partial lines bounded even for multi-megabyte events. Dump data
// goes only to the digest and this counter, never application logs.
type dumpCounter struct {
	start, complete bool
	lines           uint64
	prefix          []byte
}

func (d *dumpCounter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if d.start {
			d.complete = false
			d.prefix = d.prefix[:0]
			if p[0] == ' ' {
				d.lines++
			}
			d.start = false
		}
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			i = len(p)
		}
		d.prefix = append(d.prefix, p[:min(i, 9-len(d.prefix))]...)
		p = p[i:]
		if len(p) > 0 {
			p = p[1:]
			d.start = true
			d.complete = string(d.prefix) == "DATA=END"
		}
	}
	return n, nil
}

func (e *Executor) runReader(ctx context.Context, j *model.Job, path string, out io.Writer, args ...string) error {
	digest, err := vr.FileDigest(path)
	if err != nil {
		return err
	}
	rec := model.ProcessRecord{LaunchID: model.NewID(), JobID: j.ID, ShipID: j.ShipID, Kind: "utility", Operation: j.Kind, Phase: "launching", BinaryDigest: digest}
	if err = e.store.PutProcess(ctx, rec); err != nil {
		return err
	}
	cmd := exec.Command(path, args...)
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	exit := -1
	if err = cmd.Start(); err == nil {
		rec.PID = cmd.Process.Pid
		rec.StartIdentity, err = supervisor.StartIdentity(rec.PID)
		// Small read-only helpers can exit before ps sees them. In that case
		// wait for completion but refuse to publish without a recorded identity.
		var persist error
		if err == nil {
			rec.Phase = "live"
			persist = e.store.PutProcess(ctx, rec)
		}
		wait := cmd.Wait()
		exit = cmd.ProcessState.ExitCode()
		err = errors.Join(err, persist, wait)
	}
	rec.Phase = "exited"
	rec.ExitCode = &exit
	if save := e.store.PutProcess(ctx, rec); save != nil {
		return save
	}
	if err != nil {
		return fmt.Errorf("%s failed. Original database preserved", filepath.Base(path))
	}
	return nil
}

// Capture regular files and directories only. Reject links and special files
// instead of following them or silently excluding user data.
func inventory(path string) (map[string]os.FileInfo, error) {
	files := map[string]os.FileInfo{}
	err := filepath.Walk(path, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(path, p)
		if err != nil {
			return err
		}
		if name == ".vere.lock" || name == ".http.ports" || name == ".urb/conn.sock" || inspectionLock(name) {
			if info.IsDir() {
				return errChanged
			}
			return nil
		}
		if len(files) >= 100000 || (!info.IsDir() && (!info.Mode().IsRegular() || !database.SingleLink(info))) {
			return errors.New("compaction requires an ordinary pier without links or special files")
		}
		files[name] = info
		return nil
	})
	return files, err
}

func unchanged(path string, old map[string]os.FileInfo) bool {
	cur, err := inventory(path)
	if err != nil || len(cur) != len(old) {
		return false
	}
	for name, info := range cur {
		before, ok := old[name]
		if !ok || !os.SameFile(info, before) || info.Size() != before.Size() || info.Mode() != before.Mode() || !info.ModTime().Equal(before.ModTime()) {
			return false
		}
	}
	return true
}
func stageRest(src, dst, except string, files map[string]os.FileInfo) error {
	for name, info := range files {
		if info.IsDir() {
			if err := os.MkdirAll(filepath.Join(dst, name), 0700); err != nil {
				return err
			}
		}
	}
	for name, info := range files {
		if name == except || info.IsDir() {
			continue
		}
		if err := copyRegular(filepath.Join(src, name), filepath.Join(dst, name), info); err != nil {
			return err
		}
	}
	return nil
}
func copyRegular(src, dst string, info os.FileInfo) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(current, info) {
		return errChanged
	}
	w, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, hash), io.LimitReader(f, info.Size()+1))
	closeErr := w.Close()
	if n != info.Size() {
		return errChanged
	}
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if digest, err := vr.FileDigest(dst); err != nil || digest != hex.EncodeToString(hash.Sum(nil)) {
		return errChanged
	}
	return nil
}
