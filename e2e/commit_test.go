//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestS14CommitRun runs a commit plus one overlay in a slot and checks the
// host copy, then switches between plain and commit runs and checks that
// mtimes stay put for unchanged sources and move for reappearing ones.
func TestS14CommitRun(t *testing.T) {
	e := newEnv(t)
	e.writeFile(".gitignore", "build/\n")
	e.writeFile(".sendaway.yml", "remote:\n  - [make]\nexclude: [skip/x]\nslots: 1\n")
	e.writeFile("a.txt", "a-commit\n")
	e.writeFile("c.txt", "c-commit\n")
	e.writeFile("s.txt", "same\n")
	e.writeFile(".env", "TOKEN=secret\n")
	e.writeFile("skip/x", "excluded\n")
	e.git("add", "-A")
	e.git("commit", "-q", "-m", "init")
	sha := strings.TrimSpace(e.git("rev-parse", "HEAD"))

	e.writeFile("a.txt", "a-dirty\n")
	e.writeFile("b.txt", "b-local\n")
	if err := os.Remove(e.path("c.txt")); err != nil {
		t.Fatal(err)
	}
	slot := []string{"SENDAWAY_SLOT=1"}
	slotRoot := e.root + ".slot-1"

	r := e.sendawayEnv(slot, "run", "--commit", "HEAD", "--overlay", "b.txt", "true")
	mustSucceed(t, "commit run", r)
	// The shared trailer pattern has no slot suffix, so take the id from this trailer directly.
	m := regexp.MustCompile(` · run (r-\d{8}-\d{6}-[0-9a-f]{4}) · log `).FindStringSubmatch(r.trailer())
	if m == nil {
		t.Fatalf("no trailer line:\n%s", r)
	}
	if lines := r.saLines(); len(lines) < 2 || !strings.HasSuffix(lines[0], " · run "+m[1]) {
		t.Errorf("start line must end with the run id: %q", lines)
	}

	const check = `cd "$ROOT.slot-1" || exit 1
[ "$(cat a.txt)" = a-commit ] || { echo "a.txt: $(cat a.txt)"; exit 1; }
[ "$(cat b.txt)" = b-local ] || { echo "b.txt: $(cat b.txt)"; exit 1; }
[ -f c.txt ] || { echo "c.txt missing"; exit 1; }
[ ! -e .env ] || { echo ".env present"; exit 1; }
[ ! -e skip/x ] || { echo "skip/x present"; exit 1; }
git rev-parse HEAD
git ls-files
stat -c %a .`
	out, err := e.remoteSh(check)
	if err != nil {
		t.Fatalf("host copy: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 || lines[0] != sha {
		t.Fatalf("host HEAD: want %s, got:\n%s", sha, out)
	}
	files := lines[1 : len(lines)-1]
	for _, p := range []string{".gitignore", ".sendaway.yml", "a.txt", "c.txt", "s.txt"} {
		if !slices.Contains(files, p) {
			t.Errorf("git ls-files on the host lacks %s: %q", p, files)
		}
	}
	st, err := os.Stat(e.root)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%o", st.Mode().Perm()); lines[len(lines)-1] != want {
		t.Errorf("host copy root mode %s, want %s", lines[len(lines)-1], want)
	}

	// probe prints the mtime of s.txt, whether it is newer than the object,
	// and the same for b.txt.
	const probe = `stat -c %y s.txt
if [ -n "$(find s.txt -newer build/b.o)" ]; then echo s-newer; else echo s-old; fi
if [ ! -e b.txt ]; then echo b-none; elif [ -n "$(find b.txt -newer build/b.o)" ]; then echo b-newer; else echo b-old; fi`
	probeOut := func(what string, r result) []string {
		t.Helper()
		mustSucceed(t, what, r)
		out := otherLines(r.stdout)
		if len(out) != 3 {
			t.Fatalf("%s: unexpected probe output:\n%s", what, r)
		}
		return out
	}

	plain := probeOut("plain run", e.sendawayEnv(slot, "run", "sh", "-c", "mkdir -p build && cp b.txt build/b.o\n"+probe))
	if plain[1] != "s-old" || plain[2] != "b-old" {
		t.Errorf("plain run: want sources older than the object, got %q", plain)
	}
	time.Sleep(1100 * time.Millisecond)

	commit := probeOut("commit run", e.sendawayEnv(slot, "run", "--commit", "HEAD", "sh", "-c", probe))
	if commit[0] != plain[0] || commit[1] != "s-old" || commit[2] != "b-none" {
		t.Errorf("commit run: want s.txt untouched (%q) and b.txt gone, got %q", plain[0], commit)
	}

	e.writeFile("b.txt", "b-edited\n")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(e.path("b.txt"), old, old); err != nil {
		t.Fatal(err)
	}
	back := probeOut("second plain run", e.sendawayEnv(slot, "run", "sh", "-c", probe))
	if back[0] != plain[0] || back[1] != "s-old" || back[2] != "b-newer" {
		t.Errorf("second plain run: want s.txt untouched (%q) and b.txt newer than the object, got %q", plain[0], back)
	}
	if _, err := e.remoteSh(`test "$(cat "$1/b.txt")" = b-edited`, slotRoot); err != nil {
		t.Errorf("b.txt content on the host: %v", err)
	}
}
