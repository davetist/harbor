//go:build darwin || linux

package database

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAlertsTrackEpochAndReaderLiveness(t *testing.T) {
	now := time.Unix(10000, 0)
	prev := Sample{Epoch: "0i12", Bytes: 2 << 30, Checked: now}
	s := Sample{Epoch: "0i12", Bytes: 4 << 30, Checked: now.Add(time.Hour), MapBytes: 64 << 30}
	s.Compare(prev)
	if !s.Rapid || s.NearLimit {
		t.Fatal(s)
	}
	s.Epoch = "0i13"
	s.Bytes = 60 << 30
	s.Compare(prev)
	if s.Rapid || !s.NearLimit {
		t.Fatal(s)
	}
	b := make([]byte, 128+64*5)
	set := binary.LittleEndian.PutUint32
	set(b, 0xbeefc0de)
	set(b[4:], 0x2c2f6002)
	set(b[16:], 4)
	for i, pid := range []uint32{22, 33, 44, 55, 66} {
		x := b[128+i*64:]
		set(x, 100)
		set(x[8:], pid)
	}
	binary.LittleEndian.PutUint64(b[128+64:], ^uint64(0))
	n, ok := staleReaders(b, func(pid int) bool { return pid != 22 })
	if !ok || n != 2 {
		t.Fatalf("counted idle, live, or obsolete slots: %d %v", n, ok)
	}
	for _, buf := range [][]byte{b[:5], b[:256], make([]byte, 500)} {
		if _, ok := staleReaders(buf, func(int) bool { return true }); ok {
			t.Fatal("accepted unknown/truncated reader layout")
		}
	}
}

func TestCatalogEstimateAndMalformedInput(t *testing.T) {
	for _, ps := range []int{4096, 16384} {
		path := filepath.Join(t.TempDir(), "data.mdb")
		data := make([]byte, ps*12)
		for i := 0; i < 2; i++ {
			m := data[i*ps:]
			le.PutUint64(m, uint64(i))
			le.PutUint16(m[10:], 8)
			le.PutUint32(m[16:], 0xbeefc0de)
			le.PutUint32(m[20:], 1)
			le.PutUint64(m[32:], 1<<30)
			le.PutUint32(m[40:], uint32(ps))
			le.PutUint16(m[94:], 1)
			le.PutUint64(m[104:], 1)
			le.PutUint64(m[120:], 2)
			le.PutUint64(m[128:], 2)
			le.PutUint64(m[136:], 11)
			le.PutUint64(m[144:], uint64(i))
		}
		page := data[2*ps : 3*ps]
		le.PutUint64(page, 2)
		le.PutUint16(page[10:], 2)
		le.PutUint16(page[12:], 20)
		for i, table := range []string{"EVENTS", "META"} {
			pos := ps - 64*(i+1)
			le.PutUint16(page[16+2*i:], uint16(pos))
			node := page[pos:]
			le.PutUint32(node, 48)
			le.PutUint16(node[4:], 2)
			le.PutUint16(node[6:], uint16(len(table)))
			copy(node[8:], table)
			db := node[8+len(table):]
			le.PutUint64(db[16:], 1)
			le.PutUint64(db[32:], uint64(i+1))
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		s, err := Read(path)
		if err != nil || s.Unused != int64(7*ps) || s.Events != 1 || s.Metadata != 2 {
			t.Fatalf("bad estimate %+v %v", s, err)
		}
		le.PutUint16(page[16:], 65535)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(path); err == nil {
			t.Fatal("out-of-page offset accepted")
		}
	}
}

func TestLatestRefusesSymlinkOrIncompleteNewestEpoch(t *testing.T) {
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(path, ".urb", "log")
	for _, name := range []string{"0i90", "0i100"} {
		if err = os.MkdirAll(filepath.Join(log, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := Latest(path); err != nil || filepath.Base(got) != "0i100" {
		t.Fatalf("latest %s %v", got, err)
	}
	if _, err := Inspect(path, false); err == nil {
		t.Fatal("incomplete epoch accepted")
	}
	if err = os.Symlink(filepath.Join(log, "0i90"), filepath.Join(log, "0i101")); err != nil {
		t.Fatal(err)
	}
	if _, err := Latest(path); err == nil {
		t.Fatal("linked epoch accepted")
	}
}

func TestMonitorCannotReleaseOfflineGuard(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lock.mdb")
	b := make([]byte, 8192)
	le.PutUint32(b, 0xbeefc0de)
	le.PutUint32(b[4:], 0x2889a002)
	if err := os.WriteFile(p, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := sampleReaders(p); !ok {
		t.Fatal("supported table not sampled")
	}
	guard, err := ExcludeClients(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sampleReaders(p); ok {
		t.Error("opened protected lock")
	}
	if err = guard.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := sampleReaders(p); !ok {
		t.Error("reader sampling did not resume")
	}
}
