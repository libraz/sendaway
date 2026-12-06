package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEvictNamesThePathItCannotRemove(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not stop root")
	}
	e := newSpaceEnv(t)
	cur := e.path("proj")
	e.mkdir(cur)
	other := e.path("other")
	dir := e.addCopy(other, other, time.Now().Add(-time.Hour))
	// A read-only subdirectory makes removing the state directory fail after
	// the copy itself is gone.
	stuck := filepath.Join(dir, "stuck")
	e.mkdir(stuck)
	if err := os.WriteFile(filepath.Join(stuck, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stuck, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o700) })

	_ = e.ensure(cur, int64(10*gib))
	notes := e.notes()
	for _, n := range notes {
		if strings.HasPrefix(n, "cannot remove "+dir+":") {
			return
		}
	}
	t.Fatalf("no note names %s: %q", dir, notes)
}
