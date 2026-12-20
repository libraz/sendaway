package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"strings"
	"syscall"

	"github.com/libraz/sendaway/internal/proto"
	"github.com/libraz/sendaway/internal/remote"
	"github.com/libraz/sendaway/internal/run"
	"github.com/libraz/sendaway/internal/runlog"
	"github.com/libraz/sendaway/internal/sshx"
)

// currentProject loads the project above the current directory.
func currentProject() (*project, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	return loadProject(cwd)
}

// runOpts are the options of `sendaway run` that precede the command.
type runOpts struct {
	// commit is the revision of --commit; haveCommit tells an empty value from none.
	commit     string
	haveCommit bool
	overlays   []string
}

// parseRunFlags splits the options of `sendaway run` from the command. Options
// end at "--" or at the first argument not starting with "-".
func parseRunFlags(args []string) (runOpts, []string, error) {
	var o runOpts
	i := 0
loop:
	for ; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			i++
			break loop
		case !strings.HasPrefix(a, "-"):
			break loop
		case a == "--commit":
			if i+1 >= len(args) {
				return o, nil, usage("--commit needs a revision")
			}
			if o.haveCommit {
				return o, nil, usage("--commit given twice")
			}
			i++
			o.commit, o.haveCommit = args[i], true
		case a == "--overlay":
			if i+1 >= len(args) {
				return o, nil, usage("--overlay needs a path")
			}
			i++
			if v := args[i]; proto.CheckRelPath(v) != nil || path.Clean(v) != v || v == "." {
				return o, nil, usage("overlay %q is not a clean root-relative path", v)
			}
			o.overlays = append(o.overlays, args[i])
		default:
			hint := ""
			if strings.HasPrefix(a, "--commit=") || strings.HasPrefix(a, "--overlay=") {
				hint = " (write --commit <rev> / --overlay <path> as two arguments)"
			}
			return o, nil, usage("unknown run option %q%s", a, hint)
		}
	}
	if len(o.overlays) > 0 && !o.haveCommit {
		return o, nil, usage("--overlay needs --commit")
	}
	if i >= len(args) {
		return o, nil, usage("run needs a command")
	}
	return o, args[i:], nil
}

func runCmd(args []string, stderr *os.File) int {
	opts, argv, err := parseRunFlags(args)
	if err != nil {
		return fail(stderr, err)
	}
	if opts.haveCommit && opts.commit == "" {
		return fail(stderr, errors.New("--commit : not a commit"))
	}
	proj, err := currentProject()
	if err != nil {
		return fail(stderr, err)
	}
	return remoteRun(proj, argv, opts)
}

func localCmd(argv []string) int {
	if len(argv) == 0 {
		return fail(os.Stderr, usage("local needs a command"))
	}
	return execMarked(argv, false)
}

func fetchCmd(args []string, stderr *os.File) int {
	id, paths, err := splitRunFlag(args)
	if err != nil {
		return fail(stderr, err)
	}
	if len(paths) == 0 {
		return fail(stderr, usage("fetch needs at least one path"))
	}
	proj, err := currentProject()
	if err != nil {
		return fail(stderr, err)
	}
	t, err := resolveTarget(proj)
	if err != nil {
		return fail(stderr, err)
	}
	store := runlog.Open(t.state, nil)
	m, err := selectRun(store, id, proj.root, t.slot, true)
	if err != nil {
		return fail(stderr, err)
	}
	return finish(run.Fetch(t.params(proj, stderr), paths, store.FetchedDir(m.ID)))
}

func forgetCmd(args []string, stderr *os.File) int {
	if len(args) > 0 {
		return fail(stderr, usage("forget takes no arguments"))
	}
	proj, err := currentProject()
	if err != nil {
		return fail(stderr, err)
	}
	t, err := resolveTarget(proj)
	if err != nil {
		return fail(stderr, err)
	}
	if code := finish(run.Forget(t.params(proj, stderr), t.state)); code != 0 {
		return code
	}
	_, _ = fmt.Fprintf(stderr, "[sendaway] %s: removed %s and its state\n", t.host, t.remote)
	return 0
}

// finish converts an Outcome of fetch or forget into an exit code.
func finish(o run.Outcome) int {
	if o.Signal != 0 {
		run.DieBySignal(o.Signal)
	}
	return o.Code
}

func shellCmd(args []string) error {
	if len(args) > 0 {
		return usage("shell takes no arguments")
	}
	proj, err := currentProject()
	if err != nil {
		return err
	}
	t, err := resolveTarget(proj)
	if err != nil {
		return err
	}
	argv, err := shellArgv(t.client, t.remote)
	if err != nil {
		return err
	}
	path, err := exec.LookPath("ssh")
	if err != nil {
		return err
	}
	return fmt.Errorf("exec ssh: %w", syscall.Exec(path, argv, os.Environ()))
}

// shellArgv builds the ssh command line (argv[0] included) for an interactive
// shell in root: the shared options minus BatchMode and -T, plus -t.
func shellArgv(c *sshx.Client, root string) ([]string, error) {
	args, err := c.SSHArgs()
	if err != nil {
		return nil, err
	}
	argv := []string{"ssh", "-t"}
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-T":
		case args[i] == "-o" && i+1 < len(args) && args[i+1] == "BatchMode=yes":
			i++
		default:
			argv = append(argv, args[i])
		}
	}
	return append(argv, "cd "+sshx.ShellQuote(root)+` && exec "$SHELL" -l`), nil
}

func remoteExec() error {
	return (&remote.Server{Version: version()}).Serve(os.Stdin, os.Stdout)
}
