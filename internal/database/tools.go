//go:build darwin || linux

package database

import (
	"errors"
	"harbor/internal/pier"
	"os"
	"path/filepath"
	"syscall"
)

// Only operator-installed binaries are eligible. No path, command or flag
// can be supplied by a browser, a pier, the current directory or PATH.
func FindTools() (Tools, error) {
	dirs := []string{"/usr/bin", "/opt/homebrew/bin", "/usr/local/bin"}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local/lib/harbor/lmdb"))
	}
	if d := os.Getenv("HARBOR_LMDB_TOOLS"); d != "" {
		dirs = []string{d}
	}
	for _, d := range dirs {
		if !filepath.IsAbs(d) || pier.TrustedDirectory(d) != nil {
			continue
		}
		trusted := func(name string) string {
			path, err := filepath.EvalSymlinks(filepath.Join(d, name))
			if err != nil || pier.TrustedDirectory(filepath.Dir(path)) != nil {
				return ""
			}
			st, err := os.Lstat(path)
			if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Mode().Perm()&0111 == 0 {
				return ""
			}
			uid := st.Sys().(*syscall.Stat_t).Uid
			if uid != 0 && uid != uint32(os.Getuid()) {
				return ""
			}
			return path
		}
		t := Tools{trusted("mdb_copy"), trusted("mdb_dump")}
		if t.Copy != "" && t.Dump != "" {
			return t, nil
		}
	}
	return Tools{}, errors.New("Install mdb_copy and mdb_dump in a trusted LMDB tools directory on the Harbor host")
}
