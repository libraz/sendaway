//go:build e2e

package e2e

import (
	"os"
	"strings"
	"testing"
	"time"
)

// TestS13MtimeBump checks that a source replaced with an mtime older than its
// object ends up newer than the object on the host, and that an unchanged
// next push neither transfers it again nor moves its mtime.
func TestS13MtimeBump(t *testing.T) {
	e := newEnv(t)
	e.writeFile(".gitignore", "build/\n")
	e.writeFile("src.c", "v1\n")
	e.git("add", "-A")
	e.git("commit", "-q", "-m", "init")
	mustSucceed(t, "build", e.sendaway("run", "sh", "-c", "mkdir -p build && touch build/obj.o"))

	e.writeFile("src.c", "v2\n")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(e.path("src.c"), old, old); err != nil {
		t.Fatal(err)
	}
	const probe = `stat -c %y src.c; find src.c -newer build/obj.o`
	r := e.sendaway("run", "sh", "-c", probe)
	mustSucceed(t, "edited run", r)
	out := otherLines(r.stdout)
	if len(out) != 2 || out[1] != "src.c" {
		t.Fatalf("after the edit, want src.c newer than build/obj.o:\n%s", r)
	}
	bumped := out[0]

	time.Sleep(1100 * time.Millisecond)
	r = e.sendaway("run", "sh", "-c", probe)
	mustSucceed(t, "unchanged run", r)
	out = otherLines(r.stdout)
	if len(out) != 2 || out[0] != bumped || out[1] != "src.c" {
		t.Fatalf("unchanged run: want src.c mtime %q and newer than build/obj.o, got %q\n%s", bumped, strings.Join(out, " | "), r)
	}
}
