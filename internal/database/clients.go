//go:build darwin || linux

package database

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"syscall"
)

// ExcludeClients guards against concurrent LMDB snapshots.
// LMDB takes a shared POSIX lock on byte zero for the lifetime of an
// environment. A backup can outlive Vere. Refuse the exchange while any
// such client is attached, and exclude new clients until after fsync.
// Never initialize a lock table or touch mutexes with another LMDB ABI.
func ExcludeClients(path string) (*ClientGuard, error) {
	clientMu.Lock()
	defer clientMu.Unlock()
	busy := errors.New("Could not exclude other LMDB clients. Wait for backups to finish before compacting.")
	if protected != nil {
		return nil, busy
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, busy
	}
	f := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size < 128 {
		f.Close()
		return nil, busy
	}
	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Start: 0, Len: 1}
	if unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lock) != nil {
		f.Close()
		return nil, busy
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, busy
	}
	protected = info
	return &ClientGuard{f}, nil
}

// SingleLink rejects aliases that could invalidate a file identity or cause
// closing a descriptor to drop a POSIX guard on a different pathname.
func SingleLink(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1
}
func deadPID(pid int) bool { return syscall.Kill(pid, 0) == syscall.ESRCH }
