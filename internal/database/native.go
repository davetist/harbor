package database

import (
	"harbor/internal/pier"
	"os"
	"path/filepath"
)

type nativeTools struct {
	copy, dump []byte
}

var bundle nativeTools

// An explicit operator override is authoritative, even if it is invalid.
// Discovery is read-only. Only a manual compaction materializes the tools.
func (b nativeTools) parent() string {
	if len(b.copy) == 0 || len(b.dump) == 0 || os.Getenv("HARBOR_LMDB_TOOLS") != "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || pier.TrustedDirectory(home) != nil {
		return ""
	}
	return home
}

func ToolsAvailable() bool {
	if bundle.parent() != "" {
		return true
	}
	_, err := FindTools()
	return err == nil
}

func PrepareTools() (Tools, func(), error) {
	return bundle.prepare()
}

func (b nativeTools) prepare() (Tools, func(), error) {
	parent := b.parent()
	if parent == "" {
		t, err := FindTools()
		return t, func() {}, err
	}
	// Keep executable files outside piers and removable data volumes. Never
	// reuse an old extraction or overwrite an operator's installed tools.
	dir, err := pier.NewTempDir(parent, ".harbor-lmdb-")
	if err != nil {
		return Tools{}, nil, err
	}
	cleanup := func() { dir.Close() }
	t := Tools{Copy: filepath.Join(dir.Path, "mdb_copy"), Dump: filepath.Join(dir.Path, "mdb_dump")}
	for path, data := range map[string][]byte{t.Copy: b.copy, t.Dump: b.dump} {
		if err := os.WriteFile(path, data, 0700); err != nil {
			cleanup()
			return Tools{}, nil, err
		}
	}
	return t, cleanup, nil
}
