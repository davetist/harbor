//go:build harbor_lmdb && (darwin || linux)

package jobs

import (
	"harbor/internal/database"
	"os"
	"path/filepath"
	"testing"
)

func TestBundledCompact(t *testing.T) {
	// Only the fixture writer and the independent postcondition check use
	// the build directory. The job must run both embedded tools.
	dir := os.Getenv("HARBOR_LMDB_FIXTURES")
	if !filepath.IsAbs(dir) {
		t.Fatal("expected a private LMDB fixture directory")
	}
	t.Setenv("HARBOR_LMDB_TOOLS", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	tools, cleanup, err := database.PrepareTools()
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	if !database.ToolsAvailable() || filepath.Dir(filepath.Dir(tools.Copy)) != home || filepath.Dir(tools.Copy) != filepath.Dir(tools.Dump) {
		t.Fatal("expected the bundled pair, even when system tools exist")
	}
	testNativeCompact(t, dir)
}
