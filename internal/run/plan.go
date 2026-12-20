package run

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/libraz/sendaway/internal/export"
	"github.com/libraz/sendaway/internal/manifest"
	"github.com/libraz/sendaway/internal/secret"
)

const (
	// largestShown is how many of the biggest files a large-tree warning names.
	largestShown = 5
	// modifiedShown is how many files the modified warning and the commit line name.
	modifiedShown = 5
	mib           = 1 << 20
)

// plan is what a push sends and what it leaves behind.
type plan struct {
	// tree is the directory the files are sent from.
	tree string
	// gitOverride holds the HEAD and index sent over the copy's; empty in a normal run.
	gitOverride string
	// send is the request manifest: the local manifest minus notSent.
	send []string
	// excludes are the anchored rsync excludes, not yet escaped.
	excludes []string
	// notSent are manifest files withheld as secret-like or excluded.
	notSent     []string
	fingerprint string
	// warnings are lines shown right after the start line.
	warnings   []string
	ignoreCase bool
}

// buildPlan lists the files under root and splits them into sent and withheld.
// exclude holds the project's root-relative exclude: entries.
func buildPlan(root string, exclude []string) (*plan, error) {
	m, err := manifest.Build(root)
	if err != nil {
		return nil, err
	}
	ignored, err := manifest.Ignored(root)
	if err != nil {
		return nil, err
	}
	p := &plan{tree: root, fingerprint: m.Fingerprint(), ignoreCase: gitBool(root, "core.ignorecase")}
	withheld, err := p.split(m, root, exclude)
	if err != nil {
		return nil, err
	}
	p.excludes = composeExcludes(ignored, withheld, exclude)
	return p, nil
}

// buildCommitPlan is buildPlan for a commit run: the files are the export's,
// which has no ignored files, and the fingerprint stays empty.
func buildCommitPlan(root string, exclude []string, ex *export.Result) (*plan, error) {
	m, err := manifest.FromDir(ex.Tree, ex.Paths)
	if err != nil {
		return nil, err
	}
	p := &plan{tree: ex.Tree, gitOverride: ex.GitDir, ignoreCase: gitBool(root, "core.ignorecase")}
	withheld, err := p.split(m, ex.Tree, exclude)
	if err != nil {
		return nil, err
	}
	p.excludes = composeExcludes(nil, withheld, exclude)
	return p, nil
}

// split divides the files of m, read from dir, into sent and secret-like or
// excluded ones, adds the warnings and returns the scopes to exclude.
func (p *plan) split(m *manifest.Manifest, dir string, exclude []string) ([]string, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	read := func(rel string) ([]byte, error) { return r.ReadFile(filepath.FromSlash(rel)) }

	sent := make(map[string]bool, len(m.Entries))
	var withheld []string
	for _, rel := range m.Paths() {
		if secret.Check(rel, exclude, read) != "" {
			p.notSent = append(p.notSent, rel)
			withheld = append(withheld, secret.Scope(rel, exclude))
			continue
		}
		p.send = append(p.send, rel)
		sent[rel] = true
	}

	if total := m.TotalSize(); total > manifest.LargeTreeBytes {
		var big []string
		for _, e := range m.Largest(largestShown) {
			big = append(big, fmt.Sprintf("%s (%.1f MiB)", e.Path, float64(e.Size)/mib))
		}
		p.warnings = append(p.warnings, fmt.Sprintf("tree is %.1f MiB, over %d MiB; largest: %s",
			float64(total)/mib, manifest.LargeTreeBytes/mib, strings.Join(big, ", ")))
	}
	var outside []string
	for _, l := range m.OutsideLinks {
		if sent[l] {
			outside = append(outside, l)
		}
	}
	if len(outside) > 0 {
		p.warnings = append(p.warnings, "symlinks pointing outside the repository are sent but dangle on the host: "+strings.Join(outside, ", "))
	}
	return withheld, nil
}

// checkCommitCwd refuses a working directory below root that the commit lacks
// while the work tree has tracked or unignored files in it. An ignored or
// empty directory is left for the host to create.
func checkCommitCwd(root, cwd string, ex *export.Result) error {
	if cwd == root {
		return nil
	}
	rel, err := filepath.Rel(root, cwd)
	if err != nil {
		return err
	}
	rel = filepath.ToSlash(rel)
	if slices.ContainsFunc(ex.Paths, func(p string) bool { return strings.HasPrefix(p, rel+"/") }) {
		return nil
	}
	out, err := exec.Command("git", "-C", root, "--literal-pathspecs", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", rel).Output()
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return fmt.Errorf("git ls-files: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		return fmt.Errorf("git ls-files: %w", err)
	}
	if len(out) == 0 {
		return nil
	}
	return fmt.Errorf("cwd %s does not exist in commit %s", rel, ex.Commit[:12])
}

// composeExcludes anchors every entry at the root. Ignored directories keep
// their trailing slash; exclude: entries have none, so they match a file or a
// directory of that name. rsync escaping is left to the transport.
func composeExcludes(ignored, withheld, exclude []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, list := range [][]string{ignored, withheld, exclude} {
		for _, p := range list {
			e := "/" + p
			if !seen[e] {
				seen[e] = true
				out = append(out, e)
			}
		}
	}
	return out
}

// caseMismatches returns the transferred names whose last element is not
// spelled byte for byte as in its parent directory.
func caseMismatches(root string, names []string) []string {
	dirs := make(map[string]map[string]bool)
	var out []string
	for _, n := range names {
		n = strings.TrimSuffix(n, "/")
		if n == "" || n == "." {
			continue
		}
		dir, base := path.Split(n)
		listing, ok := dirs[dir]
		if !ok {
			entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
			if err != nil {
				dirs[dir] = nil
				continue
			}
			listing = make(map[string]bool, len(entries))
			for _, e := range entries {
				listing[e.Name()] = true
			}
			dirs[dir] = listing
		}
		if listing != nil && !listing[base] {
			out = append(out, n)
		}
	}
	return out
}

// checkRoot verifies that root is the top level of a git work tree with a .git directory.
func checkRoot(root string) error {
	out, err := exec.Command("git", "-C", root, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return fmt.Errorf("git rev-parse: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		return fmt.Errorf("git rev-parse: %w", err)
	}
	top, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil || top != root {
		return errors.New(".sendaway.yml must sit at the git top level")
	}
	if fi, err := os.Lstat(filepath.Join(root, ".git")); err != nil || !fi.IsDir() {
		return errors.New("git worktrees are not supported")
	}
	return nil
}

// gitBool reads a boolean git config key; unset or unreadable is false.
func gitBool(root, key string) bool {
	out, err := exec.Command("git", "-C", root, "config", "--bool", "--get", key).Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// checkDest refuses a pull into root when any element of a destination path
// is a symlink, so nothing is written outside the repository.
func checkDest(root string, files []string) error {
	checked := make(map[string]bool)
	for _, f := range files {
		parts := strings.Split(f, "/")
		for i := range parts {
			rel := strings.Join(parts[:i+1], "/")
			if checked[rel] {
				continue
			}
			checked[rel] = true
			fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				break
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("pull destination %s is a symlink; refusing to write through it", rel)
			}
		}
	}
	return nil
}

// commitLine names the commit of a commit run and its expanded overlays.
func commitLine(sha string, overlays []string) string {
	s := "commit " + sha[:12]
	if len(overlays) == 0 {
		return s
	}
	shown, more := overlays, 0
	if len(overlays) > modifiedShown {
		shown, more = overlays[:modifiedShown], len(overlays)-modifiedShown
	}
	s += " with overlays: " + strings.Join(shown, ", ")
	if more > 0 {
		s += fmt.Sprintf(", and %d more", more)
	}
	return s
}

// modifiedLine is the warning for synced files the remote run changed.
func modifiedLine(paths []string) string {
	shown, more := paths, 0
	if len(paths) > modifiedShown {
		shown, more = paths[:modifiedShown], len(paths)-modifiedShown
	}
	s := fmt.Sprintf("remote run modified %d synced files (not copied back): %s", len(paths), strings.Join(shown, ", "))
	if more > 0 {
		s += fmt.Sprintf(" … and %d more", more)
	}
	return s + " — add this target to local: or list the files in pull:"
}
