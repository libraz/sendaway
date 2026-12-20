// Package export keeps, per host copy, a local export of a commit plus
// overlay paths taken from the work tree: the source a commit run sends.
//
// exports/<key>/ under the local state directory holds tree/ (the files),
// git/index (a secret index, so the user's .git/index is never written) and
// git/HEAD. An existing export is moved to the new commit with a two-tree
// read-tree, which leaves unchanged files and their mtimes alone, and is then
// verified; any doubt falls back to a full re-create. Files whose content
// equals the work tree take the work tree's mtime.
//
// state.json is removed before tree/ is touched and written last, so an
// interrupted Prepare always leads to a full re-create. Callers hold the
// copy's local lock (LockPath) around Prepare.
package export

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const (
	exportsDir = "exports"
	locksDir   = "locks"
	stateName  = "state.json"
	treeName   = "tree"
	gitName    = "git"
	probeName  = ".case-probe"
)

// clearedEnv lists the variables that would point git at another repository,
// index or object store.
var clearedEnv = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE",
	"GIT_OBJECT_DIRECTORY", "GIT_COMMON_DIR", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
}

// secretConfig keeps repository settings that reshape an index away from the
// secret one.
var secretConfig = []string{
	"-c", "core.sparseCheckout=false",
	"-c", "core.splitIndex=false",
	"-c", "core.fsmonitor=false",
	"-c", "core.untrackedCache=false",
}

// PrepareParams describes one export.
type PrepareParams struct {
	// Root is the local work tree.
	Root string
	// State is the local sendaway state directory, parent of exports/ and locks/.
	State string
	// Remote is the root of the host copy; it selects the export.
	Remote string
	// Commit is the full sha returned by Resolve.
	Commit string
	// Overlays are root-relative paths whose work tree state replaces the commit's.
	Overlays []string
}

// Result is a prepared export.
type Result struct {
	// Tree is the directory to send as the copy's files.
	Tree string
	// GitDir holds the HEAD and index to send as the copy's .git/HEAD and .git/index.
	GitDir string
	// Commit is the full sha of the exported commit.
	Commit string
	// Paths lists the files of Tree, slash-separated and sorted.
	Paths []string
	// OverlayFiles is the expanded overlay set, sorted: files copied from the
	// work tree and commit files removed because the work tree lacks them.
	OverlayFiles []string
}

// treeFile is one blob of the commit.
type treeFile struct {
	path string
	mode string
}

func (f treeFile) regular() bool { return f.mode == "100644" || f.mode == "100755" }

// Key names the export and the local lock of the host copy at remoteRoot.
func Key(remoteRoot string) string {
	sum := sha256.Sum256([]byte(remoteRoot))
	return hex.EncodeToString(sum[:])[:16]
}

// LockPath is the local lock file of the host copy with the given key.
func LockPath(stateDir, key string) string {
	return filepath.Join(stateDir, locksDir, key+".lock")
}

// Resolve turns rev into the full sha of a commit of the repository at root.
func Resolve(root, rev string) (string, error) {
	notCommit := fmt.Errorf("--commit %s: not a commit", rev)
	if rev == "" || strings.HasPrefix(rev, "-") {
		return "", notCommit
	}
	ctx := context.Background()
	out, err := run(ctx, gitCommand(ctx, "-C", root, "rev-parse", "--verify", "--quiet", rev+"^{commit}"))
	if err != nil {
		return "", notCommit
	}
	return strings.TrimSpace(string(out)), nil
}

// Prepare brings the export of p.Remote to p.Commit plus p.Overlays.
func Prepare(ctx context.Context, p PrepareParams) (*Result, error) {
	root, err := filepath.Abs(p.Root)
	if err != nil {
		return nil, err
	}
	stateDir, err := filepath.Abs(p.State)
	if err != nil {
		return nil, err
	}
	exports := filepath.Join(stateDir, exportsDir)
	dir := filepath.Join(exports, Key(p.Remote))
	x := &exporter{ctx: ctx, root: root, tree: filepath.Join(dir, treeName), gitDir: filepath.Join(dir, gitName)}

	out, err := x.git(false, false, "rev-parse", p.Commit+"^{tree}")
	if err != nil {
		return nil, fmt.Errorf("export: %w", err)
	}
	treeID := strings.TrimSpace(string(out))
	files, err := x.lsTree(p.Commit)
	if err != nil {
		return nil, err
	}
	if err := checkCase(exports, p.Commit, files); err != nil {
		return nil, err
	}
	ov, err := x.expand(p.Overlays, files)
	if err != nil {
		return nil, err
	}
	rootInfo, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("export: %w", err)
	}
	mode := rootInfo.Mode().Perm()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("export: %w", err)
	}
	statePath := filepath.Join(dir, stateName)
	prev := readState(statePath, root, p.Remote)
	if err := os.Remove(statePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("export: %w", err)
	}
	if prev == nil || x.incremental(prev, treeID, mode) != nil {
		if err := x.recreate(treeID, mode); err != nil {
			return nil, err
		}
	}
	if err := x.mirror(p.Commit, files, ov); err != nil {
		return nil, err
	}
	paths, err := x.applyOverlays(files, ov)
	if err != nil {
		return nil, err
	}

	head := filepath.Join(x.gitDir, "HEAD")
	if err := os.WriteFile(head, []byte(p.Commit+"\n"), 0o644); err != nil { //nolint:gosec // HEAD is sent as the copy's .git/HEAD
		return nil, fmt.Errorf("export: %w", err)
	}
	if err := os.Chmod(head, 0o644); err != nil {
		return nil, fmt.Errorf("export: %w", err)
	}
	overlayFiles := sortedKeys(ov.all)
	st := state{Root: root, Remote: p.Remote, Commit: p.Commit, Tree: treeID, OverlayFiles: overlayFiles}
	if err := writeState(statePath, st); err != nil {
		return nil, fmt.Errorf("export: %w", err)
	}
	return &Result{Tree: x.tree, GitDir: x.gitDir, Commit: p.Commit, Paths: paths, OverlayFiles: overlayFiles}, nil
}

// exporter runs the git children of one Prepare.
type exporter struct {
	ctx    context.Context
	root   string
	tree   string
	gitDir string
}

// git runs git in the repository. secret switches to the export's index and
// work tree; literal takes pathspecs literally.
func (x *exporter) git(secret, literal bool, args ...string) ([]byte, error) {
	argv := []string{"-C", x.root}
	if literal {
		argv = append(argv, "--literal-pathspecs")
	}
	if secret {
		argv = append(argv, secretConfig...)
		argv = append(argv, "--work-tree="+x.tree)
	}
	cmd := gitCommand(x.ctx, append(argv, args...)...)
	if secret {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+filepath.Join(x.gitDir, "index"))
	}
	return run(x.ctx, cmd)
}

// lsTree lists the blobs of commit sorted by path, rejecting gitlinks.
func (x *exporter) lsTree(commit string) ([]treeFile, error) {
	out, err := x.git(false, false, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, fmt.Errorf("export: %w", err)
	}
	recs := splitZ(out)
	files := make([]treeFile, 0, len(recs))
	for _, rec := range recs {
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		mode, _, _ := strings.Cut(meta, " ")
		if mode == "160000" {
			return nil, fmt.Errorf("git submodule %q is not supported", p)
		}
		files = append(files, treeFile{path: p, mode: mode})
	}
	slices.SortFunc(files, func(a, b treeFile) int { return strings.Compare(a.path, b.path) })
	return files, nil
}

func (x *exporter) wtPath(rel string) string { return filepath.Join(x.root, filepath.FromSlash(rel)) }

func (x *exporter) treePath(rel string) string { return filepath.Join(x.tree, filepath.FromSlash(rel)) }

// gitCommand builds a git child with the repository-locating variables cleared.
func gitCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(clearedEnv, name)
	})
	return cmd
}

// gitError carries git's stderr as its message.
type gitError struct {
	msg string
	err error
}

func (e *gitError) Error() string { return e.msg }

func (e *gitError) Unwrap() error { return e.err }

func run(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return out, &gitError{msg: msg, err: err}
	}
	return out, nil
}

func splitZ(out []byte) []string {
	out = bytes.TrimSuffix(out, []byte{0})
	if len(out) == 0 {
		return nil
	}
	return strings.Split(string(out), "\x00")
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
