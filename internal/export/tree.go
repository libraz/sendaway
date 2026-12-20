package export

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/libraz/sendaway/internal/proto"
)

// state is the content of state.json.
type state struct {
	Root         string   `json:"root"`
	Remote       string   `json:"remote"`
	Commit       string   `json:"commit"`
	Tree         string   `json:"tree"`
	OverlayFiles []string `json:"overlay_files"`
}

// readState returns the previous state when it belongs to root and remote
// and the export it describes can be updated in place.
func readState(name, root, remote string) *state {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil
	}
	var st state
	if json.Unmarshal(b, &st) != nil || st.Root != root || st.Remote != remote || st.Tree == "" {
		return nil
	}
	for _, f := range st.OverlayFiles {
		if proto.CheckRelPath(f) != nil || path.Clean(f) != f || f == "." {
			return nil
		}
	}
	dir := filepath.Dir(name)
	if fi, err := os.Lstat(filepath.Join(dir, treeName)); err != nil || !fi.IsDir() {
		return nil
	}
	if _, err := os.Lstat(filepath.Join(dir, gitName, "index")); err != nil {
		return nil
	}
	return &st
}

func writeState(name string, st state) error {
	if st.OverlayFiles == nil {
		st.OverlayFiles = []string{}
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(name), "."+filepath.Base(name)+".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), name)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// incremental moves the export from prev to treeID in place and verifies it.
func (x *exporter) incremental(prev *state, treeID string, mode fs.FileMode) error {
	for _, f := range prev.OverlayFiles {
		if err := removeFile(x.tree, f); err != nil {
			return err
		}
	}
	if len(prev.OverlayFiles) > 0 {
		out, err := x.git(true, true, append([]string{"ls-files", "-z", "--"}, prev.OverlayFiles...)...)
		if err != nil {
			return err
		}
		// A pathspec also matches as a prefix, so only exact entries count.
		want := map[string]bool{}
		for _, f := range prev.OverlayFiles {
			want[f] = true
		}
		restore := make([]string, 0, len(prev.OverlayFiles))
		for _, p := range splitZ(out) {
			if want[p] {
				restore = append(restore, p)
				want[p] = false
			}
		}
		if len(restore) > 0 {
			if _, err := x.git(true, true, append([]string{"checkout-index", "-f", "--"}, restore...)...); err != nil {
				return err
			}
		}
	}
	// A content change leaves refresh at exit 0, so only verification decides.
	_, _ = x.git(true, false, "update-index", "-q", "--refresh")
	if _, err := x.git(true, false, "read-tree", "-m", "-u", prev.Tree, treeID); err != nil {
		return err
	}
	bad, err := x.verify()
	if err != nil {
		return err
	}
	if bad != "" {
		return fmt.Errorf("not clean: %s", bad)
	}
	return chmodIfNeeded(x.tree, mode)
}

// recreate rebuilds tree/ and git/ from scratch.
func (x *exporter) recreate(treeID string, mode fs.FileMode) error {
	if err := x.ctx.Err(); err != nil {
		return err
	}
	for _, d := range []string{x.tree, x.gitDir} {
		if err := os.RemoveAll(d); err != nil {
			return fmt.Errorf("export: %w", err)
		}
	}
	if err := os.Mkdir(x.gitDir, 0o700); err != nil {
		return fmt.Errorf("export: %w", err)
	}
	if err := os.Mkdir(x.tree, 0o700); err != nil {
		return fmt.Errorf("export: %w", err)
	}
	if err := os.Chmod(x.tree, mode); err != nil {
		return fmt.Errorf("export: %w", err)
	}
	if _, err := x.git(true, false, "read-tree", "-m", "-u", treeID); err != nil {
		return fmt.Errorf("export: %w", err)
	}
	bad, err := x.verify()
	if err != nil {
		return fmt.Errorf("export: %w", err)
	}
	if bad != "" {
		return fmt.Errorf("export: tree is not clean after a full re-create: %s", bad)
	}
	return nil
}

// verify returns the first path that shows tree/ differs from the secret
// index: an untracked file, a modified entry or an empty directory.
func (x *exporter) verify() (string, error) {
	out, err := x.git(true, false, "ls-files", "-z", "--others")
	if err != nil {
		return "", err
	}
	if others := splitZ(out); len(others) > 0 {
		return others[0], nil
	}
	if _, err := x.git(true, false, "diff-files", "--quiet"); err != nil {
		ee, ok := errors.AsType[*exec.ExitError](err)
		if !ok || ee.ExitCode() != 1 {
			return "", err
		}
		out, err := x.git(true, false, "diff-files", "--name-only", "-z")
		if err != nil {
			return "", err
		}
		if names := splitZ(out); len(names) > 0 {
			return names[0], nil
		}
		return "(modified entry)", nil
	}
	var empty string
	err = filepath.WalkDir(x.tree, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() || p == x.tree {
			return nil
		}
		f, err := os.Open(p) //nolint:gosec // directory inside the export
		if err != nil {
			return err
		}
		_, rerr := f.Readdirnames(1)
		_ = f.Close()
		if errors.Is(rerr, io.EOF) {
			rel, _ := filepath.Rel(x.tree, p)
			empty = filepath.ToSlash(rel) + "/"
			return filepath.SkipAll
		}
		return rerr
	})
	return empty, err
}

// mirror gives each export file whose content equals the work tree the work
// tree's mtime. Overlay paths are left to applyOverlays.
func (x *exporter) mirror(commit string, files []treeFile, ov *overlaySet) error {
	type stamp struct {
		size  int64
		mtime time.Time
	}
	before := map[string]stamp{}
	for _, f := range files {
		if !f.regular() || ov.all[f.path] {
			continue
		}
		if fi, err := os.Lstat(x.wtPath(f.path)); err == nil && fi.Mode().IsRegular() {
			before[f.path] = stamp{fi.Size(), fi.ModTime()}
		}
	}
	out, err := x.git(false, false, "-c", "core.fsmonitor=false", "diff-index", "-z", "--name-only", "--no-renames", commit, "--")
	if err != nil {
		return fmt.Errorf("export: %w", err)
	}
	maybe := map[string]bool{}
	for _, p := range splitZ(out) {
		maybe[p] = true
	}
	// diff-index never looks at assume-unchanged or skip-worktree entries.
	out, err = x.git(false, false, "-c", "core.fsmonitor=false", "ls-files", "-v", "-z")
	if err != nil {
		return fmt.Errorf("export: %w", err)
	}
	for _, rec := range splitZ(out) {
		tag, p, ok := strings.Cut(rec, " ")
		if ok && len(tag) == 1 && (tag == "S" || 'a' <= tag[0] && tag[0] <= 'z') {
			maybe[p] = true
		}
	}

	for _, f := range files {
		st, ok := before[f.path]
		if !ok {
			continue
		}
		dst := x.treePath(f.path)
		fi, err := os.Lstat(dst)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() != st.size {
			continue
		}
		if maybe[f.path] {
			if same, err := sameBytes(x.wtPath(f.path), dst); err != nil || !same {
				continue
			}
			again, err := os.Lstat(x.wtPath(f.path))
			if err != nil || again.Size() != st.size || !again.ModTime().Equal(st.mtime) {
				continue
			}
		}
		// Chtimes moves ctime, which makes the next refresh rehash the file.
		if fi.ModTime().Equal(st.mtime) {
			continue
		}
		if err := os.Chtimes(dst, time.Time{}, st.mtime); err != nil {
			return fmt.Errorf("export: %w", err)
		}
	}
	return nil
}

// removeFile removes rel from tree along with the parent directories that
// become empty, up to tree itself. A missing rel is not an error.
func removeFile(tree, rel string) error {
	name := filepath.Join(tree, filepath.FromSlash(rel))
	if err := os.Remove(name); err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil
		}
		return err
	}
	for dir := filepath.Dir(name); strings.HasPrefix(dir, tree+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			break
		}
	}
	return nil
}

func chmodIfNeeded(dir string, mode fs.FileMode) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if fi.Mode().Perm() == mode {
		return nil
	}
	return os.Chmod(dir, mode)
}

func sameBytes(a, b string) (bool, error) {
	ba, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	bb, err := os.ReadFile(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ba, bb), nil
}
