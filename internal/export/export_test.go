package export

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/libraz/sendaway/internal/lock"
	"github.com/libraz/sendaway/internal/runlog"
)

const testRemote = "/home/u/proj.slot-1"

// staleTime is an mtime no fixture step produces on its own.
var staleTime = time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)

// commit1 is the content of the first fixture commit.
var commit1 = map[string]string{
	"plain/a.txt":  "plain\n",
	"pov.txt":      "pov\n",
	"same.txt":     "same\n",
	"chg.txt":      "one\n",
	"only1/z.txt":  "z\n",
	"ov/m.txt":     "m\n",
	"ov/del.txt":   "del\n",
	"ov/dir/a.txt": "dir a\n",
	"ov/dir/b.txt": "dir b\n",
	"ov/d/x.txt":   "d x\n",
	"ov/d/y.txt":   "d y\n",
}

// commit2 is commit1 with chg.txt changed, only1/ removed and only2.txt added.
func commit2() map[string]string {
	m := maps.Clone(commit1)
	m["chg.txt"] = "two\n"
	delete(m, "only1/z.txt")
	m["only2.txt"] = "only two\n"
	return m
}

// isolate keeps the user's git configuration and environment out of the test.
func isolate(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		var stderr []byte
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			stderr = ee.Stderr
		}
		t.Fatalf("git %v: %v\n%s", args, err, stderr)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mtime(t *testing.T, name string) time.Time {
	t.Helper()
	fi, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime()
}

func chtimes(t *testing.T, name string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(name, at, at); err != nil {
		t.Fatal(err)
	}
}

// fixture is a repository with commits c1 (commit1) and c2 (commit2, HEAD)
// whose root has mode 0750, and an empty state directory.
type fixture struct {
	root, state string
	c1, c2      string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	isolate(t)
	f := &fixture{root: t.TempDir(), state: t.TempDir()}
	git(t, f.root, "init", "-q")
	for rel, content := range commit1 {
		write(t, f.root, rel, content)
	}
	git(t, f.root, "add", "-A")
	git(t, f.root, "commit", "-q", "-m", "one")
	f.c1 = git(t, f.root, "rev-parse", "HEAD")
	write(t, f.root, "chg.txt", "two\n")
	remove(t, f.root, "only1/z.txt")
	write(t, f.root, "only2.txt", "only two\n")
	git(t, f.root, "add", "-A")
	git(t, f.root, "commit", "-q", "-m", "two")
	f.c2 = git(t, f.root, "rev-parse", "HEAD")
	if err := os.Chmod(f.root, 0o750); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) params(commit string, overlays ...string) PrepareParams {
	return PrepareParams{Root: f.root, State: f.state, Remote: testRemote, Commit: commit, Overlays: overlays}
}

// dir is the export directory, derived from the documented layout.
func (f *fixture) dir() string { return filepath.Join(f.state, "exports", Key(testRemote)) }
func (f *fixture) tree() string {
	return filepath.Join(f.dir(), "tree")
}

func mustPrepare(t *testing.T, p PrepareParams) *Result {
	t.Helper()
	res, err := Prepare(t.Context(), p)
	if err != nil {
		t.Fatalf("Prepare(%s, %v): %v", p.Commit, p.Overlays, err)
	}
	return res
}

// checkTree asserts that tree holds exactly the files of want with their
// content, and exactly the directories those files need.
func checkTree(t *testing.T, tree string, want map[string]string) {
	t.Helper()
	gotFiles := map[string]string{}
	gotDirs := map[string]bool{}
	err := filepath.WalkDir(tree, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == tree {
			return err
		}
		rel, _ := filepath.Rel(tree, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			gotDirs[rel] = true
			return nil
		}
		gotFiles[rel] = read(t, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	wantDirs := map[string]bool{}
	for rel := range want {
		for d := path.Dir(rel); d != "."; d = path.Dir(d) {
			wantDirs[d] = true
		}
	}
	if g, w := slices.Sorted(maps.Keys(gotFiles)), slices.Sorted(maps.Keys(want)); !slices.Equal(g, w) {
		t.Fatalf("tree files\n got %q\nwant %q", g, w)
	}
	if g, w := slices.Sorted(maps.Keys(gotDirs)), slices.Sorted(maps.Keys(wantDirs)); !slices.Equal(g, w) {
		t.Errorf("tree directories\n got %q\nwant %q", g, w)
	}
	for rel, content := range want {
		if gotFiles[rel] != content {
			t.Errorf("%s = %q, want %q", rel, gotFiles[rel], content)
		}
	}
}

func readStateFile(t *testing.T, dir string) state {
	t.Helper()
	var st state
	if err := json.Unmarshal([]byte(read(t, filepath.Join(dir, "state.json"))), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// prepareModel is the pairwise table over prior, overlay, priorOverlay and wt.
const prepareModel = `
none,deleted-locally,none,stat-dirty | other-commit,modified-tracked,untracked,equal | broken,untracked-new,none,equal
broken,type-change,none,differs | same-commit,type-change,tracked,equal | other-commit,deleted-locally,tracked,differs
same-commit,untracked-new,untracked,stat-dirty | other-commit,untracked-new,none,stat-dirty | same-commit,none,untracked,equal
same-commit,directory,none,differs | other-commit,directory,untracked,equal | broken,deleted-locally,none,stat-dirty
other-commit,none,tracked,differs | other-commit,type-change,untracked,differs | none,deleted-locally,none,equal
none,type-change,none,stat-dirty | other-commit,directory,tracked,equal | same-commit,modified-tracked,none,stat-dirty
other-commit,none,tracked,stat-dirty | same-commit,deleted-locally,tracked,differs | broken,none,none,stat-dirty
same-commit,modified-tracked,tracked,differs | same-commit,untracked-new,tracked,differs | broken,modified-tracked,none,stat-dirty
broken,directory,none,stat-dirty | none,none,none,differs | none,modified-tracked,none,differs
none,directory,none,differs | other-commit,deleted-locally,untracked,stat-dirty | none,untracked-new,none,equal
`

// setupOverlay prepares the work tree under ov/ for one overlay kind and
// returns the overlay arguments with the paths they add and remove.
func setupOverlay(t *testing.T, root, kind string) (args, adds, dels []string) {
	t.Helper()
	switch kind {
	case "none":
		return nil, nil, nil
	case "modified-tracked":
		write(t, root, "ov/m.txt", "m, edited locally\n")
		return []string{"ov/m.txt"}, []string{"ov/m.txt"}, nil
	case "untracked-new":
		write(t, root, "ov/new.txt", "new locally\n")
		return []string{"ov/new.txt"}, []string{"ov/new.txt"}, nil
	case "deleted-locally":
		remove(t, root, "ov/del.txt")
		return []string{"ov/del.txt"}, nil, []string{"ov/del.txt"}
	case "directory":
		write(t, root, "ov/dir/a.txt", "dir a, edited locally\n")
		remove(t, root, "ov/dir/b.txt")
		write(t, root, "ov/dir/c.txt", "dir c, new locally\n")
		return []string{"ov/dir"}, []string{"ov/dir/a.txt", "ov/dir/c.txt"}, []string{"ov/dir/b.txt"}
	case "type-change":
		remove(t, root, "ov/d/x.txt")
		remove(t, root, "ov/d/y.txt")
		remove(t, root, "ov/d")
		write(t, root, "ov/d", "d is a file now\n")
		return []string{"ov/d"}, []string{"ov/d"}, []string{"ov/d/x.txt", "ov/d/y.txt"}
	}
	t.Fatalf("unknown overlay kind %q", kind)
	return nil, nil, nil
}

func TestExportPrepare(t *testing.T) {
	var rows [][]string
	for line := range strings.SplitSeq(strings.TrimSpace(prepareModel), "\n") {
		for cell := range strings.SplitSeq(line, "|") {
			rows = append(rows, strings.Split(strings.TrimSpace(cell), ","))
		}
	}
	if len(rows) != 30 {
		t.Fatalf("model has %d rows, want 30", len(rows))
	}
	for _, row := range rows {
		prior, overlay, priorOverlay, wt := row[0], row[1], row[2], row[3]
		t.Run(strings.Join(row, ","), func(t *testing.T) {
			f := newFixture(t)
			switch wt {
			case "differs":
				write(t, f.root, "plain/a.txt", "plain, edited locally\n")
			case "stat-dirty":
				chtimes(t, filepath.Join(f.root, "plain/a.txt"), staleTime)
			}
			args, adds, dels := setupOverlay(t, f.root, overlay)
			var priorArgs []string
			switch priorOverlay {
			case "tracked":
				write(t, f.root, "pov.txt", "pov, edited locally\n")
				priorArgs = []string{"pov.txt"}
			case "untracked":
				write(t, f.root, "pov-new.txt", "pov new locally\n")
				priorArgs = []string{"pov-new.txt"}
			}

			var priorMtime time.Time
			if prior != "none" {
				pp := f.params(f.c1, priorArgs...)
				if prior == "same-commit" {
					pp.Commit = f.c2
				}
				mustPrepare(t, pp)
				priorMtime = mtime(t, filepath.Join(f.tree(), "plain/a.txt"))
				if prior == "broken" {
					write(t, f.tree(), "junk.txt", "not in the index\n")
					write(t, f.tree(), "same.txt", "rewritten in the export\n")
				}
			}

			res := mustPrepare(t, f.params(f.c2, args...))

			want := commit2()
			for _, d := range dels {
				delete(want, d)
			}
			for _, a := range adds {
				want[a] = read(t, filepath.Join(f.root, a))
			}
			checkTree(t, f.tree(), want)
			if res.Tree != f.tree() {
				t.Errorf("Tree = %q, want %q", res.Tree, f.tree())
			}
			if g, w := res.Paths, slices.Sorted(maps.Keys(want)); !slices.Equal(g, w) {
				t.Errorf("Paths\n got %q\nwant %q", g, w)
			}

			wantOverlay := slices.Sorted(slices.Values(append(slices.Clone(adds), dels...)))
			if !slices.Equal(res.OverlayFiles, wantOverlay) {
				t.Errorf("OverlayFiles = %q, want %q", res.OverlayFiles, wantOverlay)
			}
			if st := readStateFile(t, f.dir()); !slices.Equal(st.OverlayFiles, wantOverlay) {
				t.Errorf("state.json overlay_files = %q, want %q", st.OverlayFiles, wantOverlay)
			}

			if wt == "equal" || wt == "stat-dirty" {
				got, w := mtime(t, filepath.Join(f.tree(), "plain/a.txt")), mtime(t, filepath.Join(f.root, "plain/a.txt"))
				if !got.Equal(w) {
					t.Errorf("plain/a.txt mtime = %v, want the work tree's %v", got, w)
				}
			}
			if prior == "same-commit" && wt == "differs" {
				if got := mtime(t, filepath.Join(f.tree(), "plain/a.txt")); !got.Equal(priorMtime) {
					t.Errorf("plain/a.txt mtime = %v, want the previous export's %v", got, priorMtime)
				}
			}

			head := filepath.Join(f.dir(), "git", "HEAD")
			if got := read(t, head); got != f.c2+"\n" {
				t.Errorf("git/HEAD = %q, want %q", got, f.c2+"\n")
			}
			if fi, err := os.Stat(head); err != nil || fi.Mode().Perm() != 0o644 {
				t.Errorf("git/HEAD mode = %v (%v), want 0644", fi.Mode().Perm(), err)
			}
			if res.GitDir != filepath.Join(f.dir(), "git") || res.Commit != f.c2 {
				t.Errorf("GitDir, Commit = %q, %q", res.GitDir, res.Commit)
			}

			rootInfo, err := os.Stat(f.root)
			if err != nil {
				t.Fatal(err)
			}
			treeInfo, err := os.Stat(f.tree())
			if err != nil {
				t.Fatal(err)
			}
			if treeInfo.Mode().Perm() != rootInfo.Mode().Perm() {
				t.Errorf("tree mode = %v, want the root's %v", treeInfo.Mode().Perm(), rootInfo.Mode().Perm())
			}
		})
	}
}

// snapshot maps every file of tree to its mtime.
func snapshot(t *testing.T, tree string) map[string]time.Time {
	t.Helper()
	out := map[string]time.Time{}
	err := filepath.WalkDir(tree, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(tree, p)
		out[filepath.ToSlash(rel)] = mtime(t, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// checkMirrored asserts that each listed export file has the work tree's mtime.
func checkMirrored(t *testing.T, f *fixture, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		got, want := mtime(t, filepath.Join(f.tree(), rel)), mtime(t, filepath.Join(f.root, rel))
		if !got.Equal(want) {
			t.Errorf("%s mtime = %v, want the work tree's %v", rel, got, want)
		}
	}
}

func TestExportMtimeMirror(t *testing.T) {
	t.Run("round-trip", func(t *testing.T) {
		f := newFixture(t)
		write(t, f.root, "plain/a.txt", "plain, edited locally\n")

		mustPrepare(t, f.params(f.c2))
		first := snapshot(t, f.tree())
		// Every file but plain/a.txt matches the work tree in c2.
		checkMirrored(t, f, "pov.txt", "same.txt", "chg.txt", "only2.txt", "ov/m.txt", "ov/d/x.txt")
		if first["plain/a.txt"].Equal(mtime(t, filepath.Join(f.root, "plain/a.txt"))) {
			t.Error("plain/a.txt differs from the work tree but took its mtime")
		}

		mustPrepare(t, f.params(f.c1))
		// chg.txt differs between c1 and the work tree; the rest still match.
		checkMirrored(t, f, "pov.txt", "same.txt", "ov/m.txt", "ov/d/x.txt")

		mustPrepare(t, f.params(f.c2))
		if second := snapshot(t, f.tree()); !maps.EqualFunc(first, second, time.Time.Equal) {
			t.Errorf("mtimes moved after switching back\nfirst  %v\nsecond %v", first, second)
		}
	})

	t.Run("stat-only-change", func(t *testing.T) {
		f := newFixture(t)
		mustPrepare(t, f.params(f.c2))
		chtimes(t, filepath.Join(f.root, "same.txt"), staleTime)
		mustPrepare(t, f.params(f.c2))
		if got := mtime(t, filepath.Join(f.tree(), "same.txt")); !got.Equal(staleTime) {
			t.Errorf("same.txt mtime = %v, want %v", got, staleTime)
		}
	})

	// Entries git does not stat must still be compared before they share a mtime.
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(strings.TrimPrefix(flag, "--"), func(t *testing.T) {
			f := newFixture(t)
			git(t, f.root, "update-index", flag, "same.txt")
			write(t, f.root, "same.txt", "SAME\n")
			chtimes(t, filepath.Join(f.root, "same.txt"), staleTime)
			mustPrepare(t, f.params(f.c2))
			name := filepath.Join(f.tree(), "same.txt")
			if got := read(t, name); got != "same\n" {
				t.Errorf("same.txt = %q, want the commit's", got)
			}
			if got := mtime(t, name); got.Equal(staleTime) {
				t.Error("same.txt differs from the work tree but took its mtime")
			}
		})
	}
}

func TestExportCrashRecovery(t *testing.T) {
	cases := []struct {
		name      string
		dropState bool
		indexLock bool
	}{
		{"missing-state", true, false},
		{"stale-index-lock", false, true},
		{"stale-index-lock-missing-state", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			mustPrepare(t, f.params(f.c1, "pov.txt"))
			write(t, f.tree(), "junk.txt", "left by a crash\n")
			write(t, f.tree(), "same.txt", "half written\n")
			if err := os.Mkdir(filepath.Join(f.tree(), "empty"), 0o750); err != nil {
				t.Fatal(err)
			}
			if tc.dropState {
				remove(t, f.dir(), "state.json")
			}
			if tc.indexLock {
				write(t, f.dir(), "git/index.lock", "")
			}

			res := mustPrepare(t, f.params(f.c2))
			checkTree(t, f.tree(), commit2())
			if len(res.OverlayFiles) != 0 {
				t.Errorf("OverlayFiles = %q, want none", res.OverlayFiles)
			}
			if _, err := os.Lstat(filepath.Join(f.dir(), "git", "index.lock")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("git/index.lock after Prepare: %v", err)
			}
			if st := readStateFile(t, f.dir()); st.Commit != f.c2 || st.Remote != testRemote {
				t.Errorf("state.json = %+v", st)
			}
		})
	}
}

// caseFolds reports whether dir resolves names case-insensitively.
func caseFolds(t *testing.T, dir string) bool {
	t.Helper()
	write(t, dir, "fold-probe", "")
	_, err := os.Lstat(filepath.Join(dir, "FOLD-PROBE"))
	return err == nil
}

func TestExportErrors(t *testing.T) {
	t.Run("resolve", func(t *testing.T) {
		f := newFixture(t)
		treeID := git(t, f.root, "rev-parse", "HEAD^{tree}")
		blobID := git(t, f.root, "rev-parse", "HEAD:same.txt")
		for _, rev := range []string{"", "-x", "--all", treeID, blobID, "no-such-rev"} {
			_, err := Resolve(f.root, rev)
			if want := fmt.Sprintf("--commit %s: not a commit", rev); err == nil || err.Error() != want {
				t.Errorf("Resolve(%q) = %v, want %q", rev, err, want)
			}
		}
	})

	t.Run("resolve-forms", func(t *testing.T) {
		f := newFixture(t)
		git(t, f.root, "tag", "-a", "v1", "-m", "v1", f.c1)
		for rev, want := range map[string]string{"v1": f.c1, f.c1[:7]: f.c1, "HEAD~1": f.c1, "HEAD": f.c2} {
			got, err := Resolve(f.root, rev)
			if err != nil || got != want {
				t.Errorf("Resolve(%q) = %q, %v, want %q", rev, got, err, want)
			}
		}
	})

	overlayCases := []struct {
		name    string
		setup   func(t *testing.T, root string)
		overlay []string
		want    string
	}{
		{"empty", nil, []string{""}, `overlay "" is not a clean root-relative path`},
		{"absolute", nil, []string{"/abs"}, `overlay "/abs" is not a clean root-relative path`},
		{"dotdot", nil, []string{"a/../b"}, `overlay "a/../b" is not a clean root-relative path`},
		{"dot-prefix", nil, []string{"./same.txt"}, `overlay "./same.txt" is not a clean root-relative path`},
		{"trailing-slash", nil, []string{"ov/"}, `overlay "ov/" is not a clean root-relative path`},
		{"dot", nil, []string{"."}, `overlay "." is not a clean root-relative path`},
		{"second-unclean", nil, []string{"same.txt", "ov//m.txt"}, `overlay "ov//m.txt" is not a clean root-relative path`},
		{"missing", nil, []string{"nope.txt"}, `overlay "nope.txt" matches no file in the working tree or the commit`},
		{
			"ignored",
			func(t *testing.T, root string) {
				t.Helper()
				write(t, root, ".gitignore", "build.log\n")
				write(t, root, "build.log", "ignored\n")
			},
			[]string{"build.log"},
			`overlay "build.log" matches no file in the working tree or the commit`,
		},
		{
			"type-conflict",
			func(t *testing.T, root string) {
				t.Helper()
				remove(t, root, "same.txt")
				write(t, root, "same.txt/b", "under a former file\n")
			},
			[]string{"same.txt/b"},
			`overlay "same.txt/b" needs "same.txt", which is a file in the commit; overlay "same.txt" as well`,
		},
	}
	for _, tc := range overlayCases {
		t.Run("overlay-"+tc.name, func(t *testing.T) {
			f := newFixture(t)
			if tc.setup != nil {
				tc.setup(t, f.root)
			}
			_, err := Prepare(t.Context(), f.params(f.c2, tc.overlay...))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Prepare = %v, want %q", err, tc.want)
			}
			if _, err := os.Lstat(f.dir()); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("export directory after a refused overlay: %v", err)
			}
		})
	}

	t.Run("type-conflict-resolved", func(t *testing.T) {
		f := newFixture(t)
		remove(t, f.root, "same.txt")
		write(t, f.root, "same.txt/b", "under a former file\n")
		mustPrepare(t, f.params(f.c2, "same.txt/b", "same.txt"))
		want := commit2()
		delete(want, "same.txt")
		want["same.txt/b"] = "under a former file\n"
		checkTree(t, f.tree(), want)
	})

	t.Run("gitlink", func(t *testing.T) {
		f := newFixture(t)
		git(t, f.root, "update-index", "--add", "--cacheinfo", "160000,"+f.c1+",sub")
		git(t, f.root, "commit", "-q", "-m", "gitlink")
		_, err := Prepare(t.Context(), f.params(git(t, f.root, "rev-parse", "HEAD")))
		if want := `git submodule "sub" is not supported`; err == nil || err.Error() != want {
			t.Fatalf("Prepare = %v, want %q", err, want)
		}
	})

	t.Run("case-only-difference", func(t *testing.T) {
		f := newFixture(t)
		blob := git(t, f.root, "rev-parse", "HEAD:same.txt")
		git(t, f.root, "update-index", "--add", "--cacheinfo", "100644,"+blob+",Case.txt")
		git(t, f.root, "update-index", "--add", "--cacheinfo", "100644,"+blob+",case.txt")
		git(t, f.root, "commit", "-q", "-m", "case")
		c3 := git(t, f.root, "rev-parse", "HEAD")
		exports := filepath.Join(f.state, "exports")
		folds := caseFolds(t, t.TempDir())

		_, err := Prepare(t.Context(), f.params(c3))
		if !folds {
			if err != nil {
				t.Fatalf("Prepare on a case-sensitive volume: %v", err)
			}
			return
		}
		want := fmt.Sprintf(`commit %s has paths that differ only in case ("Case.txt", "case.txt"), and %s is case-insensitive`, c3[:12], exports)
		if err == nil || err.Error() != want {
			t.Fatalf("Prepare = %v, want %q", err, want)
		}
		if _, err := os.Lstat(f.dir()); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("export directory after the case check: %v", err)
		}
	})
}

// makeExport creates an export directory for remote whose last use is at
// used, recorded in state.json or, without it, in the directory itself.
func makeExport(t *testing.T, state, remote string, withState bool, used time.Time) string {
	t.Helper()
	dir := filepath.Join(state, "exports", Key(remote))
	write(t, dir, "tree/f.txt", "f\n")
	chtimes(t, filepath.Join(dir, "tree"), used)
	if withState {
		write(t, dir, "state.json", "{}")
		chtimes(t, filepath.Join(dir, "state.json"), used)
	}
	chtimes(t, dir, used)
	return dir
}

func exists(t *testing.T, name string) bool {
	t.Helper()
	_, err := os.Lstat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func TestExportPrune(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	old := now.Add(-runlog.MaxAge - time.Hour)
	recent := now.Add(-runlog.MaxAge + time.Hour)
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, "locks"), 0o700); err != nil {
		t.Fatal(err)
	}

	oldState := makeExport(t, state, "/r/old-state", true, old)
	recentState := makeExport(t, state, "/r/recent-state", true, old)
	chtimes(t, filepath.Join(recentState, "state.json"), recent)
	staleStateFreshDir := makeExport(t, state, "/r/stale-state-fresh-dir", true, old)
	chtimes(t, staleStateFreshDir, recent)
	oldDir := makeExport(t, state, "/r/old-dir", false, old)
	recentDir := makeExport(t, state, "/r/recent-dir", false, recent)
	self := makeExport(t, state, "/r/self", true, old)
	held := makeExport(t, state, "/r/held", true, old)

	l, err := lock.Acquire(t.Context(), LockPath(state, Key("/r/held")), []byte("holder"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Release() }()

	if err := Prune(state, Key("/r/self"), []byte(`{"argv":["sendaway","prune exports"]}`), now); err != nil {
		t.Fatal(err)
	}
	for dir, keep := range map[string]bool{
		oldState:           false,
		recentState:        true,
		staleStateFreshDir: false,
		oldDir:             false,
		recentDir:          true,
		self:               true,
		held:               true,
	} {
		if got := exists(t, dir); got != keep {
			t.Errorf("%s kept = %v, want %v", filepath.Base(dir), got, keep)
		}
	}
	if got := read(t, LockPath(state, Key("/r/held"))); got != "holder" {
		t.Errorf("held lock record = %q, want it untouched", got)
	}
}

func TestExportRemove(t *testing.T) {
	holder := []byte(`{"argv":["sendaway","forget"]}`)

	t.Run("free", func(t *testing.T) {
		f := newFixture(t)
		mustPrepare(t, f.params(f.c2))
		removed, err := Remove(f.state, testRemote, holder)
		if err != nil || !removed {
			t.Fatalf("Remove = %v, %v, want true", removed, err)
		}
		if exists(t, f.dir()) {
			t.Error("export still present")
		}
	})

	t.Run("held", func(t *testing.T) {
		f := newFixture(t)
		mustPrepare(t, f.params(f.c2))
		if err := os.MkdirAll(filepath.Join(f.state, "locks"), 0o700); err != nil {
			t.Fatal(err)
		}
		l, err := lock.Acquire(t.Context(), LockPath(f.state, Key(testRemote)), []byte("run"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Release() }()
		removed, err := Remove(f.state, testRemote, holder)
		if err != nil || removed {
			t.Fatalf("Remove = %v, %v, want false", removed, err)
		}
		if !exists(t, filepath.Join(f.tree(), "same.txt")) {
			t.Error("export removed while its lock was held")
		}
	})

	t.Run("absent", func(t *testing.T) {
		removed, err := Remove(t.TempDir(), testRemote, holder)
		if err != nil || !removed {
			t.Fatalf("Remove = %v, %v, want true", removed, err)
		}
	})
}

func TestExportLeavesRepoIndex(t *testing.T) {
	f := newFixture(t)
	chtimes(t, filepath.Join(f.root, "same.txt"), staleTime)
	write(t, f.root, "ov/m.txt", "m, edited locally\n")
	write(t, f.root, "untracked.txt", "untracked\n")
	index := filepath.Join(f.root, ".git", "index")
	sum := sha256.Sum256([]byte(read(t, index)))
	before := mtime(t, index)

	for _, p := range []PrepareParams{
		f.params(f.c2, "ov/m.txt", "untracked.txt"),
		f.params(f.c1, "ov/m.txt"),
		f.params(f.c2),
	} {
		mustPrepare(t, p)
		if got := sha256.Sum256([]byte(read(t, index))); got != sum {
			t.Fatalf("after Prepare(%s, %v): .git/index content changed", p.Commit[:12], p.Overlays)
		}
		if got := mtime(t, index); !got.Equal(before) {
			t.Fatalf("after Prepare(%s, %v): .git/index mtime %v, want %v", p.Commit[:12], p.Overlays, got, before)
		}
		if exists(t, index+".lock") {
			t.Fatal(".git/index.lock exists")
		}
	}
}

func TestExportSparseConfig(t *testing.T) {
	f := newFixture(t)
	git(t, f.root, "config", "core.sparseCheckout", "true")
	write(t, f.root, ".git/info/sparse-checkout", "/plain/\n")
	git(t, f.root, "read-tree", "-m", "-u", "HEAD")
	if exists(t, filepath.Join(f.root, "same.txt")) {
		t.Fatal("fixture: sparse checkout left same.txt in the work tree")
	}
	git(t, f.root, "config", "core.splitIndex", "true")
	git(t, f.root, "update-index", "--split-index")
	shared := func() []string {
		m, err := filepath.Glob(filepath.Join(f.root, ".git", "sharedindex.*"))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	sharedBefore := shared()

	mustPrepare(t, f.params(f.c2))
	checkTree(t, f.tree(), commit2())

	entries, err := os.ReadDir(filepath.Join(f.dir(), "git"))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"HEAD", "index"}; !slices.Equal(names, want) {
		t.Errorf("git/ holds %q, want %q", names, want)
	}
	if got := shared(); !slices.Equal(got, sharedBefore) {
		t.Errorf(".git shared index files %q, want %q", got, sharedBefore)
	}
	cmd := exec.Command("git", "-C", f.root, "ls-files", "-v")
	cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+filepath.Join(f.dir(), "git", "index"))
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(commit2()) {
		t.Errorf("secret index has %d entries, want %d", len(lines), len(commit2()))
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "H ") {
			t.Errorf("secret index entry %q is not a plain cached entry", l)
		}
	}
}
