package export

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/libraz/sendaway/internal/manifest"
	"github.com/libraz/sendaway/internal/proto"
)

// overlaySet is the expansion of the overlay arguments.
type overlaySet struct {
	add []string // present in the work tree, sorted
	del []string // in the commit but not in the work tree, sorted
	all map[string]bool
}

// checkCase fails when the commit has names that differ only in case and the
// exports directory folds case.
func checkCase(exports, commit string, files []treeFile) error {
	names := map[string]bool{}
	for _, f := range files {
		for p := f.path; p != "."; p = path.Dir(p) {
			names[p] = true
		}
	}
	folded := map[string]string{}
	var a, b string
	for _, n := range sortedKeys(names) {
		k := strings.ToLower(n)
		if prev, ok := folded[k]; ok {
			a, b = prev, n
			break
		}
		folded[k] = n
	}
	if a == "" {
		return nil
	}
	insensitive, err := caseInsensitive(exports)
	if err != nil {
		return fmt.Errorf("export: %w", err)
	}
	if !insensitive {
		return nil
	}
	return fmt.Errorf("commit %s has paths that differ only in case (%q, %q), and %s is case-insensitive", short(commit), a, b, exports)
}

func caseInsensitive(dir string) (bool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	probe := filepath.Join(dir, probeName)
	f, err := os.OpenFile(probe, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return false, err
	}
	_ = f.Close()
	defer func() { _ = os.Remove(probe) }()
	_, err = os.Lstat(filepath.Join(dir, strings.ToUpper(probeName)))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// expand resolves the overlay arguments against the work tree and the commit.
func (x *exporter) expand(overlays []string, files []treeFile) (*overlaySet, error) {
	for _, o := range overlays {
		if proto.CheckRelPath(o) != nil || path.Clean(o) != o || o == "." {
			return nil, fmt.Errorf("overlay %q is not a clean root-relative path", o)
		}
	}
	commit := make(map[string]bool, len(files))
	for _, f := range files {
		commit[f.path] = true
	}
	add, del := map[string]bool{}, map[string]bool{}
	origin := map[string]string{}
	for _, o := range overlays {
		m, err := manifest.BuildPaths(x.root, []string{o})
		if err != nil {
			if msg, ok := strings.CutPrefix(err.Error(), "git ls-files: "); ok {
				return nil, fmt.Errorf("overlay %q: %s", o, msg)
			}
			return nil, err
		}
		listed := map[string]bool{}
		for _, e := range m.Entries {
			if within(e.Path, o) {
				listed[e.Path] = true
				add[e.Path] = true
				if _, ok := origin[e.Path]; !ok {
					origin[e.Path] = o
				}
			}
		}
		n := len(listed)
		for _, f := range files {
			if within(f.path, o) && !listed[f.path] {
				del[f.path] = true
				n++
			}
		}
		if n == 0 {
			return nil, fmt.Errorf("overlay %q matches no file in the working tree or the commit", o)
		}
	}
	ov := &overlaySet{add: sortedKeys(add), del: sortedKeys(del), all: map[string]bool{}}
	for _, a := range ov.add {
		for d := path.Dir(a); d != "."; d = path.Dir(d) {
			if commit[d] && !del[d] {
				return nil, fmt.Errorf("overlay %q needs %q, which is a file in the commit; overlay %q as well", origin[a], d, d)
			}
		}
		ov.all[a] = true
	}
	for _, d := range ov.del {
		ov.all[d] = true
	}
	return ov, nil
}

func within(p, o string) bool { return p == o || strings.HasPrefix(p, o+"/") }

// applyOverlays removes the overlay paths the work tree lacks, copies the
// rest from the work tree and returns the resulting file list.
func (x *exporter) applyOverlays(files []treeFile, ov *overlaySet) ([]string, error) {
	del := slices.Clone(ov.del)
	copies := make([]string, 0, len(ov.add))
	for _, rel := range ov.add {
		fi, err := os.Lstat(x.wtPath(rel))
		switch {
		case err == nil && (fi.Mode().IsRegular() || fi.Mode()&fs.ModeSymlink != 0):
			copies = append(copies, rel)
		case err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
			del = append(del, rel)
		default:
			return nil, fmt.Errorf("export: %w", err)
		}
	}
	for _, rel := range del {
		if err := removeFile(x.tree, rel); err != nil {
			return nil, fmt.Errorf("export: %w", err)
		}
	}
	for _, rel := range copies {
		if err := x.copyEntry(rel); err != nil {
			return nil, fmt.Errorf("export: %w", err)
		}
	}

	present := make(map[string]bool, len(files)+len(copies))
	for _, f := range files {
		present[f.path] = true
	}
	for _, rel := range del {
		delete(present, rel)
	}
	for _, rel := range copies {
		present[rel] = true
	}
	return sortedKeys(present), nil
}

// copyEntry replaces the export's rel with the work tree's file or symlink.
func (x *exporter) copyEntry(rel string) error {
	src, dst := x.wtPath(rel), x.treePath(rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}

	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	// The opened file's stat pairs the copied content with its mtime.
	fi, err = in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(dst, fi.Mode().Perm()); err != nil {
		return err
	}
	return os.Chtimes(dst, time.Time{}, fi.ModTime())
}
