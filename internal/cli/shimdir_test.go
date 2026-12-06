package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// An empty PATH entry names the current directory, as it does for the shell,
// shim.Resolve and doctor's pathHead.
func TestShimDirForEmptyPathEntry(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	dir := resolvedTemp(t)
	if err := os.Symlink(exe, filepath.Join(dir, "mytool")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("PATH", string(os.PathListSeparator)+filepath.Join(dir, "none"))
	if got := shimDirFor("mytool", self); got != "." {
		t.Fatalf("shimDirFor = %q, want %q", got, ".")
	}
}
