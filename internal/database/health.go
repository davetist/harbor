// Package database inspects the active Vere event log without opening a
// transaction or attaching a system LMDB library to Vere's shared mutexes.
package database

import (
	"bytes"
	"encoding/binary"
	"errors"
	"harbor/internal/pier"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"time"
)

type Tools struct{ Copy, Dump string }

type Sample struct {
	Epoch          string    `json:"epoch"`
	Checked        time.Time `json:"checked"`
	Bytes          int64     `json:"bytes"`
	MapBytes       int64     `json:"mapBytes"`
	Unused         int64     `json:"unused"`
	Events         uint64    `json:"events"`
	Metadata       uint64    `json:"metadata"`
	Stale          int       `json:"stale"`
	ReadersChecked bool      `json:"readersChecked"`
	Rapid          bool      `json:"rapid"`
	NearLimit      bool      `json:"nearLimit"`
	Bloated        bool      `json:"bloated"`
}

func (s *Sample) Compare(base Sample) {
	elapsed := s.Checked.Sub(base.Checked)
	s.Rapid = base.Epoch == s.Epoch && elapsed > 0 && elapsed <= time.Hour && s.Bytes-base.Bytes >= 1<<30
	s.NearLimit = s.MapBytes > 0 && s.Bytes >= s.MapBytes-s.MapBytes/5
	s.Bloated = s.Unused >= 512<<20 && s.Unused >= s.Bytes/4
}

func (s Sample) Warning() bool { return s.Stale > 0 || s.NearLimit || s.Bloated || s.Rapid }

var invalid = errors.New("could not verify the current LMDB event log")
var le = binary.LittleEndian

// Latest never falls back to a previous epoch if the newest is incomplete.
func Latest(path string) (string, error) {
	if err := pier.VerifyRegistered(path, false); err != nil {
		return "", err
	}
	log := filepath.Join(path, ".urb", "log")
	dirs, err := os.ReadDir(log)
	if err != nil {
		return "", err
	}
	var last uint64
	var name string
	for _, d := range dirs {
		if !strings.HasPrefix(d.Name(), "0i") {
			continue
		}
		n, err := strconv.ParseUint(d.Name()[2:], 10, 64)
		if err != nil || !d.IsDir() || "0i"+strconv.FormatUint(n, 10) != d.Name() {
			return "", invalid
		}
		if name == "" || n > last {
			last = n
			name = d.Name()
		}
	}
	if name == "" {
		return "", invalid
	}
	return filepath.Join(log, name), nil
}

func openRegular(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !SingleLink(info) {
		return nil, invalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, invalid
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		f.Close()
		return nil, invalid
	}
	return f, nil
}

func Inspect(path string, running bool) (Sample, error) {
	dir, err := Latest(path)
	if err != nil {
		return Sample{}, err
	}
	s, err := Read(filepath.Join(dir, "data.mdb"))
	if err != nil {
		return Sample{}, err
	}
	s.Epoch = filepath.Base(dir)
	if running {
		s.Stale, s.ReadersChecked = sampleReaders(filepath.Join(dir, "lock.mdb"))
	}
	return s, nil
}

// Read only the two meta headers and the single catalog leaf of a 64-bit,
// little-endian LMDB v1 environment. Never follow event data pointers. A
// changing snapshot, unsupported layout or extra database is not an estimate.
func Read(path string) (Sample, error) {
	f, err := openRegular(path)
	if err != nil {
		return Sample{}, err
	}
	defer f.Close()
	for i := 0; i < 3; i++ {
		s, err := readCatalog(f)
		if err == nil {
			return s, nil
		}
	}
	return Sample{}, invalid
}
func readCatalog(f *os.File) (Sample, error) {
	var zero Sample
	st, err := f.Stat()
	if err != nil {
		return zero, err
	}
	var headers [2][152]byte
	a, b := headers[0][:], headers[1][:]
	if _, err = f.ReadAt(a, 0); err != nil {
		return zero, err
	}
	size := int64(le.Uint32(a[40:]))
	if size != 4096 && size != 16384 {
		return zero, invalid
	}
	if _, err = f.ReadAt(b, size); err != nil {
		return zero, err
	}
	for i, m := range headers {
		if le.Uint64(m[:]) != uint64(i) || le.Uint16(m[10:]) != 8 || le.Uint32(m[16:]) != 0xbeefc0de || le.Uint32(m[20:]) != 1 || int64(le.Uint32(m[40:])) != size {
			return zero, invalid
		}
	}
	m := a
	if le.Uint64(b[144:]) > le.Uint64(a[144:]) {
		m = b
	}
	last, root := le.Uint64(m[136:]), le.Uint64(m[128:])
	if root < 2 || root > last || last >= uint64(st.Size()/size) || le.Uint64(m[120:]) != 2 || le.Uint16(m[94:]) != 1 {
		return zero, invalid
	}
	used := uint64(2)
	account := func(db []byte) bool {
		for _, offset := range []int{8, 16, 24} {
			pages := le.Uint64(db[offset:])
			if pages > last+1-used {
				return false
			}
			used += pages
		}
		return true
	}
	if !account(m[40:]) || !account(m[88:]) {
		return zero, invalid
	}
	page := make([]byte, size)
	if _, err = f.ReadAt(page, int64(root)*size); err != nil {
		return zero, err
	}
	if le.Uint64(page) != root || le.Uint16(page[10:]) != 2 || le.Uint16(page[12:]) != 20 {
		return zero, invalid
	}
	s := Sample{Bytes: st.Size(), MapBytes: int64(le.Uint64(m[32:])), Checked: time.Now().UTC()}
	if s.MapBytes < s.Bytes {
		return zero, invalid
	}
	for _, off := range []int{16, 18} {
		pos := int(le.Uint16(page[off:]))
		if pos < 20 || pos+8 > len(page) {
			return zero, invalid
		}
		n := page[pos:]
		k := int(le.Uint16(n[6:]))
		if le.Uint32(n) != 48 || le.Uint16(n[4:]) != 2 || 8+k+48 > len(n) {
			return zero, invalid
		}
		db := n[8+k:]
		if !account(db) {
			return zero, invalid
		}
		entries := le.Uint64(db[32:])
		switch string(n[8 : 8+k]) {
		case "EVENTS":
			s.Events = entries
		case "META":
			s.Metadata = entries
		default:
			return zero, invalid
		}
	}
	if s.Metadata == 0 || s.Events == 0 {
		return zero, invalid
	}
	var verify [152]byte
	if _, err = f.ReadAt(verify[:], int64(le.Uint64(m))*size); err != nil || !bytes.Equal(verify[:], m) {
		return zero, invalid
	}
	s.Unused = int64(last+1-used) * size
	s.Compare(Sample{})
	return s, nil
}

// Reader slots are cache-line padded. Only examine slots within numreaders.
// Restart can leave obsolete PID bytes beyond that boundary. PID reuse or
// permission denial is not proof of death. Never write the live lock file.
func staleReaders(b []byte, dead func(int) bool) (int, bool) {
	if len(b) < 128 || le.Uint32(b) != 0xbeefc0de {
		return 0, false
	}
	var n int
	offsetSlots := 128
	switch le.Uint32(b[4:]) {
	case 0x28462002, 0x28570002:
		offsetSlots = 64 // v2 POSIX semaphore builds store both locks outside this file.
		n = int(le.Uint32(b[16:]))
	case 0x2c2f6002, 0x2cd82002, 0x2889a002:
		n = int(le.Uint32(b[16:]))
	case 0x10001:
		// Legacy signatures do not uniquely identify Linux mutex sizes.
		if runtime.GOOS != "darwin" {
			return 0, false
		}
		n = int(le.Uint32(b[48:]))
	default:
		return 0, false
	}
	if n > (len(b)-offsetSlots)/64 {
		return 0, false
	}
	count := 0
	for i := 0; i < n; i++ {
		slot := b[offsetSlots+i*64:]
		pid := int(int32(le.Uint32(slot[8:])))
		if pid > 1 && le.Uint64(slot) != ^uint64(0) && dead(pid) {
			count++
		}
	}
	return count, true
}

// POSIX record locks belong to the process. Closing any descriptor for the
// locked inode would drop the exclusion, even one opened by a monitor that
// sampled the ship's state before it stopped. Harbor runs one utility at a
// time. Serialize lock-file opens and skip only the protected inode.
var clientMu sync.Mutex
var protected os.FileInfo

type ClientGuard struct{ *os.File }

func (g *ClientGuard) Close() error {
	clientMu.Lock()
	defer clientMu.Unlock()
	protected = nil
	return g.File.Close()
}

func sampleReaders(path string) (int, bool) {
	clientMu.Lock()
	defer clientMu.Unlock()
	info, err := os.Lstat(path)
	if err != nil || (protected != nil && os.SameFile(info, protected)) {
		return 0, false
	}
	lock, err := openRegular(path)
	if err != nil {
		return 0, false
	}
	defer lock.Close()
	data, err := io.ReadAll(io.LimitReader(lock, 1<<20))
	if err != nil {
		return 0, false
	}
	return staleReaders(data, deadPID)
}
