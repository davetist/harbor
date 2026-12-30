//go:build darwin || linux

package database

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBundledToolsUsePrivateDisposableFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HARBOR_LMDB_TOOLS", "")
	pair := nativeTools{[]byte("copy"), []byte("dump")}
	tools, cleanup, err := pair.prepare()
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for path, expected := range map[string]string{tools.Copy: "copy", tools.Dump: "dump"} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0700 || filepath.Dir(filepath.Dir(path)) != home {
			t.Fatalf("unexpected tool %q: %v", path, err)
		}
		if content, err := os.ReadFile(path); err != nil || string(content) != expected {
			t.Fatal("wrong utility contents")
		}
	}
	cleanup()
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatal("extraction survived cleanup")
	}
	t.Setenv("HARBOR_LMDB_TOOLS", filepath.Join(home, "missing"))
	if _, _, err := pair.prepare(); err == nil || ToolsAvailable() {
		t.Fatal("invalid explicit override must not fall back to bundled tools")
	}
}
