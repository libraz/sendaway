package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/libraz/sendaway/internal/config"
	"github.com/libraz/sendaway/internal/match"
	"github.com/libraz/sendaway/internal/proto"
	"github.com/libraz/sendaway/internal/run"
	"github.com/libraz/sendaway/internal/shim"
)

// shimMain handles an invocation under a command name. It returns only when
// the command could not be started or the remote run has ended.
func shimMain(args []string) int {
	name := filepath.Base(args[0])
	argv := append([]string{name}, args[1:]...)
	if shim.Passthrough() {
		return execUnmarked(argv)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fail(os.Stderr, err)
	}
	proj, err := loadProject(cwd)
	if errors.Is(err, errNoProject) {
		return execUnmarked(argv)
	}
	if err != nil {
		return fail(os.Stderr, err)
	}
	if match.Decide(argv, proj.cfg.Remote, proj.cfg.Local) == match.Local {
		return execMarked(argv, false)
	}
	return remoteRun(proj, argv, runOpts{})
}

// remoteRun runs argv on the host and ends the process as the command did.
// It returns only a failure code.
func remoteRun(proj *project, argv []string, opts runOpts) int {
	t, err := resolveTarget(proj)
	if err != nil {
		return fail(os.Stderr, err)
	}
	home, _ := os.UserHomeDir()
	o := run.Exec(run.ExecParams{
		Params:   t.params(proj, os.Stderr),
		Project:  proj.cfg,
		Argv:     argv,
		Commit:   opts.commit,
		Overlays: opts.overlays,
		Label:    label(proj.cfg, argv),
		Cwd:      proj.cwd,
		StateDir: t.state,
		Environ:  os.Environ(),
		Home:     home,
		Stdout:   os.Stdout,
	})
	if o.Local {
		return execMarked(argv, true)
	}
	return finish(o)
}

// label is the short description of argv the host shows in ps: the matching
// remote rule as written, else the basename of argv[0]. It is made valid,
// cleaned and then cut to proto.MaxLabelLen at a rune boundary.
func label(cfg *config.Project, argv []string) string {
	var s string
	if i := match.Index(cfg.Remote, argv); i >= 0 {
		s = strings.Join(cfg.Remote[i], " ")
	} else if len(argv) > 0 && argv[0] != "" {
		s = filepath.Base(argv[0])
	}
	s = proto.CleanText(strings.ToValidUTF8(s, "\uFFFD"))
	if len(s) <= proto.MaxLabelLen {
		return s
	}
	n := proto.MaxLabelLen
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// execUnmarked replaces the process with the real argv[0].
func execUnmarked(argv []string) int {
	return execReal(argv, func(path string, full []string) error {
		return shim.Exec(path, full, os.Environ())
	})
}

// execMarked is execUnmarked with SENDAWAY_PASSTHROUGH=1 added; nice lowers
// the priority first.
func execMarked(argv []string, nice bool) int {
	return execReal(argv, func(path string, full []string) error {
		return shim.ExecLocal(path, full, os.Environ(), nice)
	})
}

// execReal resolves argv[0] and runs do; do returns only on failure.
func execReal(argv []string, do func(path string, full []string) error) int {
	path, err := realPath(argv[0])
	if err != nil {
		return fail(os.Stderr, err)
	}
	err = do(path, append([]string{path}, argv[1:]...))
	return fail(os.Stderr, fmt.Errorf("exec %s: %w", path, err))
}

// realPath finds the executable behind name, skipping the shim directory.
func realPath(name string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	self, _ := selfInfo() // nil when unavailable
	dir := shimDirFor(name, self)
	if dir == "" {
		return exec.LookPath(name)
	}
	path, err := shim.Resolve(name, dir, os.Getenv("PATH"))
	if err != nil {
		return "", err
	}
	if sameAsSelf(path, self) {
		return "", fmt.Errorf("%s: %w", name, shim.ErrNotFound)
	}
	return path, nil
}

// shimDirFor returns the directory holding the shim for name: the first PATH
// entry whose name is this binary, else the install-shims directory if it
// exists, else "".
func shimDirFor(name string, self os.FileInfo) string {
	if self != nil {
		for _, entry := range shim.PathDirs(os.Getenv("PATH")) {
			if fi, err := os.Stat(filepath.Join(entry, name)); err == nil && os.SameFile(fi, self) { //nolint:gosec // PATH entries are probed by design
				return entry
			}
		}
	}
	if d, err := shimDirPath(); err == nil {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			return d
		}
	}
	return ""
}

func selfInfo() (os.FileInfo, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return os.Stat(exe)
}

func sameAsSelf(path string, self os.FileInfo) bool {
	if self == nil {
		return false
	}
	fi, err := os.Stat(path) //nolint:gosec // PATH entries are probed by design
	return err == nil && os.SameFile(fi, self)
}
