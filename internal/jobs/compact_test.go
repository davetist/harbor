//go:build darwin || linux

package jobs

import (
	"context"
	"golang.org/x/sys/unix"
	"harbor/internal/backup"
	"harbor/internal/database"
	"harbor/internal/model"
	"harbor/internal/pier"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompactRefusesRunningOrUnconfirmedStorage(t *testing.T) {
	ex, st, s, _ := utilityMappingExecutor(t)
	ctx := context.Background()
	ex.EnableBackups(filepath.Join(t.TempDir(), "backups"))
	ex.SetReady(true)
	for _, state := range []string{"running", "starting", "failed", "externally_running", "stopped"} {
		s.State = state
		s.DesiredRunning = state == "stopped"
		if err := st.PutShip(ctx, s); err != nil {
			t.Fatal(err)
		}
		if _, err := ex.Submit(ctx, model.JobRequest{ShipID: s.ID, Kind: "compact", Trigger: "manual"}); err == nil {
			t.Fatal("admitted", state)
		}
	}
}
func TestNativeCompact(t *testing.T) {
	dir := os.Getenv("HARBOR_LMDB_TOOLS")
	if dir == "" {
		t.Skip("set HARBOR_LMDB_TOOLS to qualified native LMDB utilities")
	}
	testNativeCompact(t, dir)
}

func testNativeCompact(t *testing.T, dir string) {
	t.Helper()
	for _, mode := range []string{"success", "changed", "guard", "inspection", "archive"} {
		t.Run(mode, func(t *testing.T) {
			ex, st, s, _ := utilityMappingExecutor(t)
			ctx := context.Background()
			s.RuntimePath, _ = os.Executable()
			s.Name = "~zod"
			if err := st.PutShip(ctx, s); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HARBOR_RECOVERY_INFO_HELPER", "1")
			t.Setenv("HARBOR_RECOVERY_INFO_ARGS", filepath.Join(t.TempDir(), "args"))
			epoch := filepath.Join(s.PierPath, ".urb/log/0i42")
			if err := os.Mkdir(epoch, 0700); err != nil {
				t.Fatal(err)
			}
			load := func(name, value string) {
				t.Helper()
				cmd := exec.Command(filepath.Join(dir, "mdb_load"), "-T", "-s", name, epoch)
				cmd.Stdin = strings.NewReader("key\n" + value + "\n")
				if err := cmd.Run(); err != nil {
					t.Fatal(err)
				}
			}
			load("META", "test")
			load("EVENTS", strings.Repeat("x", 70000))
			load("EVENTS", "small")
			original := filepath.Join(epoch, "data.mdb")
			before, err := os.ReadFile(original)
			if err != nil {
				t.Fatal(err)
			}
			backups := filepath.Join(t.TempDir(), "backups")
			if mode == "archive" {
				if err = os.WriteFile(backups, []byte("existing"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "inspection" {
				t.Setenv("HARBOR_RECOVERY_INFO_MUTATE", "1")
			}
			if mode == "guard" {
				release, err := pier.Guard(s.PierPath)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			if mode == "changed" {
				real := ex.verifyOffline
				ex.verifyOffline = func(ctx context.Context, staged model.Ship, id model.ID) error {
					if err := real(ctx, staged, id); err != nil {
						return err
					}
					return os.WriteFile(filepath.Join(staged.PierPath, ".urb/log/0i42/data.mdb"), []byte("bad"), 0600)
				}
			}
			ex.EnableBackups(backups)
			ex.SetReady(true)
			id, err := ex.Submit(ctx, model.JobRequest{ShipID: s.ID, Kind: "compact", Trigger: "manual"})
			if err != nil {
				t.Fatal(err)
			}
			if err = ex.RunOne(ctx); err != nil {
				t.Fatal(err)
			}
			j, err := st.GetJob(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(original)
			if err != nil {
				t.Fatal(err)
			}
			if mode != "success" {
				if j.Phase != "failed" || string(before) != string(after) {
					t.Fatalf("failure replaced original: %s %s", j.Phase, j.Error)
				}
				return
			}
			if j.Phase != "completed" || len(after) >= len(before) {
				t.Fatalf("did not compact: %s %s", j.Phase, j.Error)
			}
			ship, err := st.GetShip(ctx, s.ID)
			if err != nil || ship.State != "stopped" || ship.DesiredRunning {
				t.Fatal("unexpected restart")
			}
			rows, err := st.ListBackups(ctx, s.ID)
			if err != nil || len(rows) != 1 {
				t.Fatal("missing recovery archive", err)
			}
			if _, err = backup.Validate(ctx, rows[0].ArchivePath); err != nil {
				t.Fatal(err)
			}
			output, err := exec.Command(filepath.Join(dir, "mdb_dump"), "-p", "-s", "EVENTS", epoch).Output()
			if err != nil || !strings.Contains(string(output), "small") {
				t.Fatal("lost event")
			}
		})
	}
}

func TestCompactExcludesAttachedDatabaseClients(t *testing.T) {
	if path := os.Getenv("HARBOR_TEST_READER_LOCK"); path != "" {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		lock := unix.Flock_t{Type: unix.F_RDLCK, Len: 1}
		if err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lock); err != nil {
			t.Fatal(err)
		}
		os.Stdout.Write([]byte{1})
		var b [1]byte
		os.Stdin.Read(b[:])
		return
	}
	path := filepath.Join(t.TempDir(), "lock.mdb")
	if err := os.WriteFile(path, make([]byte, 8192), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCompactExcludesAttachedDatabaseClients$")
	cmd.Env = append(os.Environ(), "HARBOR_TEST_READER_LOCK="+path)
	r, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	w, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var ready [1]byte
	_, readErr := io.ReadFull(r, ready[:])
	f, lockErr := database.ExcludeClients(path)
	if f != nil {
		f.Close()
	}
	w.Close()
	if err = cmd.Wait(); err != nil || readErr != nil || ready[0] != 1 || lockErr == nil {
		t.Fatalf("reader not excluded %v %v %v", err, readErr, lockErr)
	}
	f, err = database.ExcludeClients(path)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestInterruptedCompactRequiresOfflineVerification(t *testing.T) {
	for _, test := range []string{"ok", "open", "mutated", "running intent", "foreign job"} {
		t.Run(test, func(t *testing.T) {
			ctx := context.Background()
			ex, st, ship, _ := utilityMappingExecutor(t)
			ship.RecoveryBlocked = true
			ship.RecoveryBlockReason = "interrupted"
			ship.DesiredRunning = test == "running intent"
			if err := st.PutShip(ctx, ship); err != nil {
				t.Fatal(err)
			}
			j := model.Job{ID: model.NewID(), ShipID: ship.ID, Kind: "compact", Phase: "queued", Trigger: "manual"}
			if err := st.CreateJob(ctx, j); err != nil {
				t.Fatal(err)
			}
			j.Phase = "interrupted"
			if err := st.UpdateJob(ctx, j); err != nil {
				t.Fatal(err)
			}
			if test == "open" || test == "foreign job" {
				p := model.ProcessRecord{JobID: j.ID, ShipID: ship.ID, Kind: "utility", LaunchID: model.NewID(), Phase: "launching", Operation: "compact"}
				if test == "foreign job" {
					p.Operation = "chop"
					p.Phase = "exited"
					p.ExitCode = new(int)
				}
				if err := st.PutProcess(ctx, p); err != nil {
					t.Fatal(err)
				}
			}
			inspected := false
			ex.verifyOffline = func(context.Context, model.Ship, model.ID) error {
				inspected = true
				if test == "mutated" {
					return errChanged
				}
				return nil
			}
			releaseErr := ex.VerifyAndReleaseHold(ctx, ship.ID)
			s, err := st.GetShip(ctx, ship.ID)
			if err != nil {
				t.Fatal(err)
			}
			if test == "ok" {
				if releaseErr != nil || !inspected || s.RecoveryBlocked || s.DesiredRunning || s.State != "stopped" {
					t.Fatal("did not safely release", releaseErr)
				}
			} else if releaseErr == nil || !s.RecoveryBlocked {
				t.Fatal("hold cleared without safe outcome")
			}
		})
	}
}

func TestDumpCounterBoundaries(t *testing.T) {
	counter := dumpCounter{start: true}
	for _, piece := range []string{"HEADER=END\n ", "key", "\n", " " + strings.Repeat("x", 70000), "\nDA", "TA=END", "\n"} {
		counter.Write([]byte(piece))
	}
	if !counter.complete || counter.lines != 2 || len(counter.prefix) > 9 {
		t.Fatal("unexpected dump boundaries")
	}
	counter.Write([]byte(" extra"))
	if counter.complete {
		t.Fatal("accepted late data")
	}
}
