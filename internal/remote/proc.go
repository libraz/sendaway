package remote

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/libraz/sendaway/internal/magic"
	"github.com/libraz/sendaway/internal/proto"
	"github.com/libraz/sendaway/internal/shim"
)

// errAborted reports that the session aborted while a process group ran.
var errAborted = errors.New("aborted")

// groupPoll is how often a signalled process group is checked for exit.
const groupPoll = 20 * time.Millisecond

const (
	// pumpBufSize is the read size of an output pipe pump.
	pumpBufSize = 32 << 10
	// noteLineBufSize bounds the buffered part of one note line.
	noteLineBufSize = 64 << 10
)

// passEnv are the variables the child inherits from remote-exec itself.
var passEnv = []string{"HOME", "USER", "LOGNAME", "SHELL", "PATH"}

const (
	// ownEnvPrefix marks sendaway's own variables, which only the host sets.
	ownEnvPrefix = "SENDAWAY_"
	// statusEnv names the per-run status file in the child environment.
	statusEnv = "SENDAWAY_STATUS"
	// statusDir in a repository state directory holds the status files, one
	// per run id, written by the command itself.
	statusDir = "status"
)

// runRequest performs the exec op from deletions to the collection list.
func (ss *session) runRequest(req *proto.Request, dir string) (proto.Exit, error) {
	req.Env = dropOwnVars(req.Env)
	status := ss.resetStatus(dir, req.Run)
	defer ss.resetStatus(dir, "")
	hadManifest, err := ss.applyDeletions(req.Root, dir, req.Manifest)
	if err != nil {
		return proto.Exit{}, err
	}
	kept := ss.mtimeRestore(req.Root, dir, req.Manifest)
	pre := stampFiles(req.Root, req.Manifest)
	// Also runs when the push fails or the session aborts before pushed.
	adjust := sync.OnceFunc(func() { ss.mtimeAdjust(req.Root, dir, req.Manifest, pre, kept, hadManifest) })
	defer adjust()
	ss.send(proto.TypeReady, nil)
	select {
	case <-ss.pushed:
	case <-ss.ctx.Done():
		return proto.Exit{}, errAborted
	}
	adjust()
	if err := writeManifest(dir, req.Manifest); err != nil {
		return proto.Exit{}, err
	}
	if err := writeGitConfig(req.Root); err != nil {
		return proto.Exit{}, err
	}
	if err := ss.prepare(req, dir, status); err != nil {
		return proto.Exit{}, err
	}
	// A line left by prepare must not stand for the command.
	status = ss.resetStatus(dir, req.Run)

	before := stampFiles(req.Root, req.Manifest)
	if err := os.MkdirAll(req.Cwd, 0o755); err != nil {
		return proto.Exit{}, err
	}
	state, err := ss.runChild(req, status)
	if err != nil {
		return proto.Exit{}, err
	}
	exit := exitStatus(state)

	paths, mode := req.Artifacts, magic.Artifacts
	if exit.Code == 0 && exit.Signal == 0 {
		paths, mode = req.Pull, magic.Pull
	}
	exit.Collect, exit.Rejected, err = collect(req.Root, paths, mode)
	if err != nil {
		return proto.Exit{}, err
	}
	exit.Modified = modified(req.Root, req.Manifest, before, exit.Collect)
	return exit, nil
}

// exitStatus converts a wait status into the code and signal of an exit frame.
func exitStatus(state *os.ProcessState) proto.Exit {
	ws, ok := state.Sys().(syscall.WaitStatus)
	if ok && ws.Signaled() {
		return proto.Exit{Code: 128 + int(ws.Signal()), Signal: int(ws.Signal())}
	}
	return proto.Exit{Code: state.ExitCode()}
}

// launchArgv wraps argv in the login shell so the host profile sets PATH,
// then re-applies the forwarded variables over whatever the profile set.
func launchArgv(env map[string]string, argv []string) []string {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	a := []string{shell, "-lc", `exec env -- "$@"`, "sendaway"}
	for _, k := range slices.Sorted(maps.Keys(env)) {
		a = append(a, k+"="+env[k])
	}
	return append(a, argv...)
}

// childEnv builds the child environment from scratch: a few variables of
// remote-exec itself, the forwarded ones, the passthrough marker and, when
// status is not empty, the status file path.
func childEnv(fwd map[string]string, status string) []string {
	env := make([]string, 0, len(passEnv)+len(fwd)+2)
	for _, k := range passEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(fwd)) {
		env = append(env, k+"="+fwd[k])
	}
	env = append(env, shim.PassthroughEnv+"=1")
	if status != "" {
		env = append(env, statusEnv+"="+status)
	}
	return env
}

// dropOwnVars returns env without sendaway's own variables, which an older
// client may still forward.
func dropOwnVars(env map[string]string) map[string]string {
	out := maps.Clone(env)
	maps.DeleteFunc(out, func(k, _ string) bool { return strings.HasPrefix(k, ownEnvPrefix) })
	return out
}

// resetStatus empties the status directory and returns the status file path
// for run, or "" when run is empty or the directory could not be made.
// Failures are noted and the run goes on.
func (ss *session) resetStatus(dir, run string) string {
	ok, err := clearStatus(filepath.Join(dir, statusDir))
	if err != nil {
		ss.note("cannot clear status directory: " + err.Error())
	}
	if !ok || run == "" {
		return ""
	}
	return filepath.Join(dir, statusDir, run)
}

// clearStatus removes the entries of the directory sd, first replacing sd
// itself when it is not a real directory; a symlink is removed, not followed.
// It reports whether sd exists as a directory afterwards.
func clearStatus(sd string) (bool, error) {
	info, err := os.Lstat(sd)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return false, err
	case !info.IsDir():
		if err := os.Remove(sd); err != nil {
			return false, err
		}
	default:
		entries, err := os.ReadDir(sd)
		for _, e := range entries {
			err = cmp.Or(err, os.RemoveAll(filepath.Join(sd, e.Name())))
		}
		return true, err
	}
	if err := os.Mkdir(sd, 0o700); err != nil {
		return false, err
	}
	return true, nil
}

// runChild runs the requested command, streaming its output as out/err frames.
func (ss *session) runChild(req *proto.Request, status string) (*os.ProcessState, error) {
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	readers, writers := []*os.File{outR}, []*os.File{outW}
	errW := outW
	var errR *os.File
	if !req.MergeOutput {
		r, w, err := os.Pipe()
		if err != nil {
			closeAll(readers, writers)
			return nil, err
		}
		errR = r
		readers, writers, errW = append(readers, r), append(writers, w), w
	}

	var wg sync.WaitGroup
	wg.Go(func() { ss.pumpFrames(outR, proto.TypeOut) })
	if errR != nil {
		wg.Go(func() { ss.pumpFrames(errR, proto.TypeErr) })
	}
	state, err := ss.runGroup(req.Cwd, launchArgv(req.Env, req.Argv), childEnv(req.Env, status), outW, errW, writers)
	ss.drain(&wg, readers)
	return state, err
}

// runGroup starts argv in a new process group with stdin on /dev/null and
// waits for it, or for the session to abort, in which case the whole group is
// stopped. The parent's copies of the output pipe ends in owned are closed
// once the process has started.
func (ss *session) runGroup(dir string, argv, env []string, stdout, stderr *os.File, owned []*os.File) (*os.ProcessState, error) {
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // running the requested command is the purpose of remote-exec
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err := cmd.Start()
	closeAll(nil, owned)
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", argv[0], err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
		return cmd.ProcessState, nil
	case <-ss.ctx.Done():
		ss.stopGroup(cmd.Process.Pid, done)
		return nil, errAborted
	}
}

// stopGroup signals the process group, escalates to SIGKILL after KillGrace,
// and returns once the leader is reaped and the group is empty.
func (ss *session) stopGroup(pgid int, reaped <-chan struct{}) {
	grace := ss.s.killGrace()
	_ = syscall.Kill(-pgid, ss.signal())
	if waitGroupGone(pgid, reaped, grace) {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	waitGroupGone(pgid, reaped, grace)
}

// waitGroupGone polls until the leader is reaped and no process remains in
// the group, or until limit passes. It reports whether the group is gone.
func waitGroupGone(pgid int, reaped <-chan struct{}, limit time.Duration) bool {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	tick := time.NewTicker(groupPoll)
	defer tick.Stop()
	for {
		select {
		case <-reaped:
			if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
				return true
			}
		default:
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			return false
		}
	}
}

// drain waits for the output pumps. A background process can keep a pipe
// open after the command exits, so the read ends are closed after KillGrace.
func (ss *session) drain(wg *sync.WaitGroup, readers []*os.File) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	t := time.NewTimer(ss.s.killGrace())
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
	closeAll(readers, nil)
	<-done
}

func closeAll(a, b []*os.File) {
	for _, f := range slices.Concat(a, b) {
		_ = f.Close()
	}
}

// pumpFrames forwards r as frames of type t until it ends.
func (ss *session) pumpFrames(r io.Reader, t proto.Type) {
	buf := make([]byte, pumpBufSize)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			ss.send(t, bytes.Clone(buf[:n]))
		}
		if err != nil {
			return
		}
	}
}

// pumpNotes forwards r line by line as note frames.
func (ss *session) pumpNotes(r io.Reader) {
	br := bufio.NewReaderSize(r, noteLineBufSize)
	for {
		line, err := br.ReadSlice('\n')
		if len(line) > 0 {
			ss.note(string(bytes.TrimRight(line, "\r\n")))
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return
		}
	}
}
