package run

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/libraz/sendaway/internal/config"
	"github.com/libraz/sendaway/internal/export"
	"github.com/libraz/sendaway/internal/lock"
	"github.com/libraz/sendaway/internal/manifest"
	"github.com/libraz/sendaway/internal/proto"
	"github.com/libraz/sendaway/internal/remote"
	"github.com/libraz/sendaway/internal/runlog"
	"github.com/libraz/sendaway/internal/sshx"
)

// envDie makes the test binary die through DieBySignal with the given signal number.
const envDie = "RUN_TEST_DIE_SIGNAL"

const testHost = "testhost"

func TestMain(m *testing.M) {
	if v := os.Getenv(envDie); v != "" {
		n, _ := strconv.Atoi(v)
		DieBySignal(syscall.Signal(n))
	}
	pingInterval = 200 * time.Millisecond
	os.Exit(m.Run())
}

// conn is one in-process remote-exec session.
type conn struct {
	inR, outW, errW *os.File
	served          chan struct{}
	lost            atomic.Bool
}

// cut drops the connection the way a dead network would. The host's output
// closes first, so the exit frame it writes on seeing stdin end never arrives.
func (c *conn) cut() {
	c.lost.Store(true)
	_ = c.outW.Close()
	_ = c.errW.Close()
	_ = c.inR.Close()
}

// pipeTransport serves sessions with an in-process remote.Server over pipes.
// The host's main copy of the root is the root itself, so Push sends nothing
// there; a slot's copy is another directory and receives the tree.
type pipeTransport struct {
	server *remote.Server

	mu     sync.Mutex
	cur    *conn
	specs  []sshx.PushSpec
	onPush func(c *conn) error
	// result is what a successful Push reports.
	result sshx.PushResult
}

func (tr *pipeTransport) Open(ctx context.Context) (*sshx.Session, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	c := &conn{inR: inR, outW: outW, errW: errW, served: make(chan struct{})}
	tr.mu.Lock()
	tr.cur = c
	tr.mu.Unlock()
	go func() {
		_ = tr.server.Serve(inR, outW)
		_ = outW.Close()
		_ = errW.Close()
		_ = inR.Close()
		close(c.served)
	}()
	stop := context.AfterFunc(ctx, c.cut)
	return &sshx.Session{
		Stdin:  inW,
		Stdout: outR,
		Stderr: errR,
		Wait: func() (int, error) {
			<-c.served
			stop()
			_ = outR.Close()
			_ = errR.Close()
			if c.lost.Load() {
				return sshLost, nil
			}
			return 0, nil
		},
	}, nil
}

func (tr *pipeTransport) Push(ctx context.Context, spec sshx.PushSpec) (sshx.PushResult, error) {
	if spec.Tree != spec.Dest {
		if err := copyInto(ctx, spec.Tree, spec.Dest); err != nil {
			return sshx.PushResult{}, err
		}
		if spec.Tree != spec.Repo {
			if err := copyInto(ctx, filepath.Join(spec.Repo, ".git"), filepath.Join(spec.Dest, ".git")); err != nil {
				return sshx.PushResult{}, err
			}
		}
		if spec.GitOverride != "" {
			for _, name := range []string{"HEAD", "index"} {
				data, err := os.ReadFile(filepath.Join(spec.GitOverride, name))
				if err != nil {
					return sshx.PushResult{}, err
				}
				if err := os.WriteFile(filepath.Join(spec.Dest, ".git", name), data, 0o600); err != nil {
					return sshx.PushResult{}, err
				}
			}
		}
	}
	tr.mu.Lock()
	tr.specs = append(tr.specs, spec)
	hook, c, res := tr.onPush, tr.cur, tr.result
	tr.mu.Unlock()
	if hook != nil {
		return sshx.PushResult{}, hook(c)
	}
	return res, nil
}

// copyInto copies the contents of src into dest; -f replaces git's read-only objects.
func copyInto(ctx context.Context, src, dest string) error {
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "cp", "-Rf", src+"/.", dest).CombinedOutput(); err != nil {
		return fmt.Errorf("copy to %s: %w: %s", dest, err, out)
	}
	return nil
}

func (tr *pipeTransport) Pull(_ context.Context, root string, files []string, dest string) error {
	if dest == root {
		return nil
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			return err
		}
		p := filepath.Join(dest, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// scriptTransport replays a fixed remote-exec stdout and ssh stderr.
type scriptTransport struct {
	stdout []byte
	stderr string
	code   int
	// hold keeps stdout open until stdin is closed, as a live host would.
	hold bool
}

func (tr *scriptTransport) Open(context.Context) (*sshx.Session, error) {
	sink := &stdinSink{closed: make(chan struct{})}
	stdout := io.Reader(bytes.NewReader(tr.stdout))
	if tr.hold {
		stdout = io.MultiReader(stdout, untilClosed(sink.closed))
	}
	return &sshx.Session{
		Stdin:  sink,
		Stdout: stdout,
		Stderr: strings.NewReader(tr.stderr),
		Wait:   func() (int, error) { return tr.code, nil },
	}, nil
}

func (tr *scriptTransport) Push(context.Context, sshx.PushSpec) (sshx.PushResult, error) {
	return sshx.PushResult{}, errors.New("push on a scripted session")
}

func (tr *scriptTransport) Pull(context.Context, string, []string, string) error {
	return errors.New("pull on a scripted session")
}

// stdinSink discards what is written to a scripted session.
type stdinSink struct {
	once   sync.Once
	closed chan struct{}
}

func (s *stdinSink) Write(b []byte) (int, error) { return len(b), nil }

func (s *stdinSink) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

// untilClosed reads nothing and ends when its channel closes.
type untilClosed chan struct{}

func (c untilClosed) Read([]byte) (int, error) {
	<-c
	return 0, io.EOF
}

// frames encodes a remote-exec stdout that starts with a current hello.
func frames(t *testing.T, rest ...func(w io.Writer) error) []byte {
	t.Helper()
	var buf bytes.Buffer
	hello, err := json.Marshal(proto.Hello{Protocol: proto.Protocol, Version: "test", OS: "linux", Arch: "amd64", TimeUnixMs: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if err := proto.WriteFrame(&buf, proto.TypeHello, hello); err != nil {
		t.Fatal(err)
	}
	for _, f := range rest {
		if err := f(&buf); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

// frame returns a writer of one frame for frames.
func frame(typ proto.Type, body string) func(io.Writer) error {
	return func(w io.Writer) error { return proto.WriteFrame(w, typ, []byte(body)) }
}

// connRefused is ssh's stderr for a host that refuses the connection.
const connRefused = "ssh: connect to host h port 22: Connection refused"

// fixture is a git repository with local and remote state directories.
// slot is the host directory of slot 1.
type fixture struct {
	root, state, remoteState, home, slot string
	tr                                   *pipeTransport
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SHELL", "/bin/sh")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	slots, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{root: root, state: t.TempDir(), remoteState: t.TempDir(), home: home, slot: filepath.Join(slots, "slot-1")}
	f.tr = &pipeTransport{server: &remote.Server{
		Version:     "test",
		StateDir:    f.remoteState,
		PingTimeout: 3 * time.Second,
		KillGrace:   time.Second,
	}}
	f.git(t, "init", "-q")
	f.write(t, "a.txt", "a\n")
	f.git(t, "add", "a.txt")
	return f
}

func (f *fixture) git(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", f.root}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (f *fixture) write(t *testing.T, rel, content string) {
	t.Helper()
	p := filepath.Join(f.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// commit commits the index and returns the full sha of HEAD.
func (f *fixture) commit(t *testing.T) string {
	t.Helper()
	f.git(t, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "c")
	out, err := exec.Command("git", "-C", f.root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// params is a run of argv in the host's main copy, all output to out.
func (f *fixture) params(out *os.File, argv ...string) ExecParams {
	return ExecParams{
		Params: Params{
			Root:      f.root,
			Host:      testHost,
			Version:   "test",
			Stderr:    out,
			Transport: f.tr,
		},
		Project:  &config.Project{},
		Argv:     argv,
		Cwd:      f.root,
		StateDir: f.state,
		Environ:  os.Environ(),
		Home:     f.home,
		Stdout:   out,
	}
}

// slotParams is params in slot 1. Commit runs use it: the fixture's main
// copy is the root itself, so only a slot receives the export.
func (f *fixture) slotParams(out *os.File, argv ...string) ExecParams {
	p := f.params(out, argv...)
	p.Remote, p.Slot = f.slot, 1
	return p
}

// runRemote runs argv through Exec against the in-process host.
func (f *fixture) runRemote(stdout, stderr *os.File, proj *config.Project, argv ...string) Outcome {
	p := f.params(stderr, argv...)
	p.Stdout = stdout
	if proj != nil {
		p.Project = proj
	}
	return Exec(p)
}

// hostState is the host's state directory of the copy at root.
func (f *fixture) hostState(root string) string {
	sum := sha256.Sum256([]byte(root))
	return filepath.Join(f.remoteState, "repos", hex.EncodeToString(sum[:])[:16])
}

// remoteManifest reads the manifest the host stored for the root.
func (f *fixture) remoteManifest(t *testing.T) ([]string, bool) {
	t.Helper()
	return f.remoteManifestAt(t, f.root)
}

// remoteManifestAt reads the manifest the host stored for the copy at root.
func (f *fixture) remoteManifestAt(t *testing.T, root string) ([]string, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.hostState(root), "manifest"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for p := range bytes.SplitSeq(data, []byte{0}) {
		if len(p) > 0 {
			out = append(out, string(p))
		}
	}
	return out, true
}

func tempFile(t *testing.T, name string) *os.File {
	t.Helper()
	fh, err := os.Create(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fh.Close() })
	return fh
}

func readAll(t *testing.T, fh *os.File) string {
	t.Helper()
	data, err := os.ReadFile(fh.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// split separates sendaway's lines from command output lines.
func split(s string) (own, other []string) {
	for l := range strings.SplitSeq(strings.TrimSuffix(s, "\n"), "\n") {
		if strings.HasPrefix(l, linePrefix) {
			own = append(own, l)
		} else if l != "" {
			other = append(other, l)
		}
	}
	return own, other
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	return lines[len(lines)-1]
}

const orderScript = `echo out1; echo err1 >&2; echo out2`

func TestRunOrderMerged(t *testing.T) {
	f := newFixture(t)
	out := tempFile(t, "merged")
	o := f.runRemote(out, out, nil, "sh", "-c", orderScript)
	got := readAll(t, out)
	if o != (Outcome{}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}
	if _, other := split(got); !slices.Equal(other, []string{"out1", "err1", "out2"}) {
		t.Fatalf("command lines = %q\n%s", other, got)
	}
}

func TestRunOrderSplit(t *testing.T) {
	f := newFixture(t)
	out, errf := tempFile(t, "stdout"), tempFile(t, "stderr")
	o := f.runRemote(out, errf, nil, "sh", "-c", orderScript)
	stderr := readAll(t, errf)
	if o != (Outcome{}) {
		t.Fatalf("outcome = %+v\n%s", o, stderr)
	}
	if got := readAll(t, out); got != "out1\nout2\n" {
		t.Fatalf("stdout = %q", got)
	}
	if _, other := split(stderr); !slices.Equal(other, []string{"err1"}) {
		t.Fatalf("stderr command lines = %q\n%s", other, stderr)
	}
	if !strings.Contains(lastLine(stderr), " exit 0 · ") {
		t.Fatalf("stderr lacks the trailer:\n%s", stderr)
	}
}

func TestExitCodes(t *testing.T) {
	f := newFixture(t)
	for _, code := range []int{0, 1, 7, 255} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			errf := tempFile(t, "stderr")
			o := f.runRemote(errf, errf, nil, "sh", "-c", "exit "+strconv.Itoa(code))
			got := readAll(t, errf)
			if o != (Outcome{Code: code}) {
				t.Fatalf("outcome = %+v, want code %d\n%s", o, code, got)
			}
			if !strings.Contains(lastLine(got), " exit "+strconv.Itoa(code)+" · ") {
				t.Fatalf("trailer = %q", lastLine(got))
			}
		})
	}
}

func TestSignalDeath(t *testing.T) {
	f := newFixture(t)
	errf := tempFile(t, "stderr")
	o := f.runRemote(errf, errf, nil, "sh", "-c", "kill -TERM $$")
	got := readAll(t, errf)
	if o.Signal != syscall.SIGTERM || o.Code != 128+int(syscall.SIGTERM) || o.Local {
		t.Fatalf("outcome = %+v, want SIGTERM\n%s", o, got)
	}
	if !strings.Contains(lastLine(got), " killed by signal 15 · ") {
		t.Fatalf("trailer = %q", lastLine(got))
	}

	t.Run("DieBySignal", func(t *testing.T) {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), envDie+"="+strconv.Itoa(int(syscall.SIGTERM)))
		err := cmd.Run()
		ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
		if err == nil || !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
			t.Fatalf("child ended with %v (%v), want death by SIGTERM", cmd.ProcessState, err)
		}
	})
}

var (
	startRe   = regexp.MustCompile(`^\[sendaway\] ` + testHost + `(?: slot \d+)? [a-z0-9]+-[a-z0-9]+ · sync \d+\.\d{2}s · run (r-\d{8}-\d{6}-[0-9a-f]{4})$`)
	trailerRe = regexp.MustCompile(`^\[sendaway\] ` + testHost + ` exit 0 · \d+\.\ds · run (r-\d{8}-\d{6}-[0-9a-f]{4}) · log (\S+)$`)
)

func TestTrailer(t *testing.T) {
	f := newFixture(t)
	for i := range 7 {
		f.write(t, "m/"+strconv.Itoa(i), "x")
	}
	f.git(t, "add", "m")

	cases := []struct {
		name, script, warning string
	}{
		{"one", `echo more >> a.txt`,
			"[sendaway] remote run modified 1 synced files (not copied back): a.txt — add this target to local: or list the files in pull:"},
		{"many", `for i in 0 1 2 3 4 5 6; do echo y >> m/$i; done`,
			"[sendaway] remote run modified 7 synced files (not copied back): m/0, m/1, m/2, m/3, m/4 … and 2 more — add this target to local: or list the files in pull:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errf := tempFile(t, "stderr")
			o := f.runRemote(errf, errf, nil, "sh", "-c", tc.script)
			got := readAll(t, errf)
			if o != (Outcome{}) {
				t.Fatalf("outcome = %+v\n%s", o, got)
			}
			own, _ := split(got)
			if len(own) < 3 {
				t.Fatalf("too few sendaway lines:\n%s", got)
			}
			if !slices.ContainsFunc(own, startRe.MatchString) {
				t.Fatalf("no start line:\n%s", got)
			}
			m := trailerRe.FindStringSubmatch(lastLine(got))
			if m == nil {
				t.Fatalf("trailer = %q", lastLine(got))
			}
			if want := filepath.Join(f.state, "runs", m[1], "output.log"); m[2] != want {
				t.Fatalf("log path = %s, want %s", m[2], want)
			}
			if w := own[len(own)-2]; w != tc.warning {
				t.Fatalf("line before trailer = %q\nwant %q", w, tc.warning)
			}
		})
	}
}

func TestRecord(t *testing.T) {
	f := newFixture(t)
	m, err := manifest.Build(f.root)
	if err != nil {
		t.Fatal(err)
	}
	out := tempFile(t, "merged")
	argv := []string{"sh", "-c", "echo hello; exit 3"}
	o := f.runRemote(out, out, nil, argv...)
	shown := readAll(t, out)
	if o != (Outcome{Code: 3}) {
		t.Fatalf("outcome = %+v\n%s", o, shown)
	}

	meta, err := runlog.Open(f.state, nil).Latest()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastLine(shown), " run "+meta.ID+" ") {
		t.Fatalf("trailer %q does not name run %s", lastLine(shown), meta.ID)
	}
	want := runlog.Meta{
		ID:          meta.ID,
		Argv:        argv,
		Cwd:         f.root,
		Root:        f.root,
		Host:        testHost,
		StartUnixMS: meta.StartUnixMS,
		DurationMS:  meta.DurationMS,
		SyncMS:      meta.SyncMS,
		Code:        3,
		Fingerprint: m.Fingerprint(),
	}
	if !reflect.DeepEqual(meta, want) {
		t.Fatalf("meta = %+v\nwant %+v", meta, want)
	}
	if meta.StartUnixMS == 0 || meta.DurationMS < meta.SyncMS {
		t.Fatalf("times: start %d, duration %d, sync %d", meta.StartUnixMS, meta.DurationMS, meta.SyncMS)
	}
	logged, err := os.ReadFile(filepath.Join(f.state, "runs", meta.ID, "output.log"))
	if err != nil {
		t.Fatal(err)
	}
	if string(logged) != shown {
		t.Fatalf("output.log differs from what was shown:\n%q\n%q", logged, shown)
	}
}

func TestPullRefused(t *testing.T) {
	f := newFixture(t)
	errf := tempFile(t, "stderr")
	o := f.runRemote(errf, errf, &config.Project{Pull: []string{"dist"}}, "sh", "-c", "mkdir -p dist && ln -s ../a.txt dist/link")
	got := readAll(t, errf)
	if o != (Outcome{Code: ExitFailure}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}
	meta, err := runlog.Open(f.state, nil).Latest()
	if err != nil {
		t.Fatal(err)
	}
	reason := "pull refused: dist/link (symlink) — the command exited 0"
	log := filepath.Join(f.state, "runs", meta.ID, "output.log")
	if want := linePrefix + reason + " · run " + meta.ID + " · log " + log; lastLine(got) != want {
		t.Fatalf("last line = %q\nwant %q", lastLine(got), want)
	}
	if meta.Code != ExitFailure || meta.Error != reason {
		t.Fatalf("meta code %d, error %q", meta.Code, meta.Error)
	}
}

func TestExcludeComposition(t *testing.T) {
	f := newFixture(t)
	f.write(t, ".gitignore", "build/\n*.log\nout*/\n")
	f.write(t, "build/obj.o", "o")
	f.write(t, "debug.log", "d")
	f.write(t, "out[1]/f", "f")
	f.write(t, ".env", "TOKEN=x\n")
	f.write(t, "config/.npmrc", "//registry.example/:_authToken=x\n")
	f.write(t, "fixtures/private/p.txt", "p")
	f.write(t, "src/secrets/k.txt", "k")
	f.write(t, "src/b.txt", "b")
	f.git(t, "add", ".gitignore", "config/.npmrc")

	errf := tempFile(t, "stderr")
	o := f.runRemote(errf, errf, &config.Project{Exclude: []string{"fixtures/private"}}, "true")
	got := readAll(t, errf)
	if o != (Outcome{}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}

	if len(f.tr.specs) != 1 {
		t.Fatalf("pushes = %d, want 1", len(f.tr.specs))
	}
	gotEx := slices.Sorted(slices.Values(f.tr.specs[0].Excludes))
	// A withheld directory is excluded whole so it is not created empty on the host.
	wantEx := []string{"/.env", "/build/", "/config/.npmrc", "/debug.log", "/fixtures/private", "/out[1]/", "/src/secrets"}
	if !slices.Equal(gotEx, wantEx) {
		t.Fatalf("excludes = %q\nwant %q", gotEx, wantEx)
	}
	sent, ok := f.remoteManifest(t)
	if wantSent := []string{".gitignore", "a.txt", "src/b.txt"}; !ok || !slices.Equal(sent, wantSent) {
		t.Fatalf("request manifest = %q (stored %v), want %q", sent, ok, wantSent)
	}
	notSent := "[sendaway] not sent (secret-like): .env, config/.npmrc, fixtures/private/p.txt, src/secrets/k.txt"
	if own, _ := split(got); !slices.Contains(own, notSent) {
		t.Fatalf("missing %q in:\n%s", notSent, got)
	}
}

func TestLostBeforePushed(t *testing.T) {
	f := newFixture(t)
	f.tr.onPush = func(c *conn) error {
		c.cut()
		return errors.New("rsync tree exited 255: connection unexpectedly closed")
	}
	errf := tempFile(t, "stderr")
	o := f.runRemote(errf, errf, nil, "sh", "-c", "touch ran")
	got := readAll(t, errf)
	if o != (Outcome{Code: ExitFailure}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}
	if want := "[sendaway] connection lost during sync — nothing ran"; lastLine(got) != want {
		t.Fatalf("last line = %q, want %q\n%s", lastLine(got), want, got)
	}
	if _, err := os.Stat(filepath.Join(f.root, "ran")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("command ran: %v", err)
	}
	if _, stored := f.remoteManifest(t); stored {
		t.Fatal("remote stored the manifest without pushed")
	}
	meta, err := runlog.Open(f.state, nil).Latest()
	if err != nil {
		t.Fatal(err)
	}
	if meta.Code != ExitFailure || meta.Error != "connection lost during sync — nothing ran" {
		t.Fatalf("meta = %+v", meta)
	}
}

// TestSlotRunsBesideMainCopy holds the main copy's run open until a run in a
// slot has finished, which one lock per project would never allow.
func TestSlotRunsBesideMainCopy(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	started, release := filepath.Join(dir, "started"), filepath.Join(dir, "release")
	slotRoot := f.root + ".slot-1"

	mainErr := tempFile(t, "main")
	done := make(chan Outcome, 1)
	go func() {
		done <- f.runRemote(mainErr, mainErr, nil, "sh", "-c",
			"touch "+started+"; while [ ! -e "+release+" ]; do sleep 0.05; done")
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the main copy's run never started:\n%s", readAll(t, mainErr))
		}
		time.Sleep(20 * time.Millisecond)
	}

	slotErr := tempFile(t, "slot")
	slotOut := tempFile(t, "slot-out")
	o := Exec(ExecParams{
		Params: Params{
			Root: f.root, Remote: slotRoot, Slot: 1, Host: testHost, Version: "test", Stderr: slotErr,
			Transport: &pipeTransport{server: f.tr.server},
		},
		Project:  &config.Project{},
		Argv:     []string{"sh", "-c", "pwd; cat a.txt; touch " + release},
		Cwd:      f.root,
		StateDir: f.state,
		Environ:  os.Environ(),
		Home:     f.home,
		Stdout:   slotOut,
	})
	if o != (Outcome{}) {
		t.Fatalf("slot run outcome = %+v\n%s", o, readAll(t, slotErr))
	}
	if got, want := readAll(t, slotOut), slotRoot+"\na\n"; got != want {
		t.Errorf("slot run output = %q, want %q", got, want)
	}
	if got := readAll(t, slotErr); strings.Count(got, testHost+" slot 1 ") != 2 {
		t.Errorf("start and closing lines must name the slot:\n%s", got)
	}
	select {
	case o := <-done:
		if o != (Outcome{}) {
			t.Errorf("main run outcome = %+v\n%s", o, readAll(t, mainErr))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the main copy's run did not finish after the slot run released it")
	}
}

// ownLines returns sendaway's lines in the output of out.
func ownLines(t *testing.T, out *os.File) []string {
	t.Helper()
	own, _ := split(readAll(t, out))
	return own
}

// exportDir is the local export of the fixture's slot.
func (f *fixture) exportDir() string {
	return filepath.Join(f.state, "exports", export.Key(f.slot))
}

func TestCommitRunSendsCommitTree(t *testing.T) {
	f := newFixture(t)
	f.write(t, "b.txt", "b\n")
	f.write(t, ".env", "TOKEN=x\n")
	f.write(t, "skip/x", "x\n")
	f.git(t, "add", "b.txt", ".env", "skip/x")
	sha := f.commit(t)
	f.write(t, "a.txt", "changed\n")
	f.write(t, "c.txt", "untracked\n")
	if err := os.Remove(filepath.Join(f.root, "b.txt")); err != nil {
		t.Fatal(err)
	}
	f.write(t, "o.txt", "overlay\n")

	out := tempFile(t, "out")
	p := f.slotParams(out, "sh", "-c", "cat a.txt b.txt o.txt .git/HEAD; [ -e c.txt ] || echo no-c")
	p.Project = &config.Project{Exclude: []string{"skip"}}
	p.Commit = "HEAD"
	p.Overlays = []string{"o.txt"}
	o := Exec(p)
	got := readAll(t, out)
	if o != (Outcome{}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}
	if _, other := split(got); !slices.Equal(other, []string{"a", "b", "overlay", sha, "no-c"}) {
		t.Fatalf("command lines = %q\n%s", other, got)
	}
	sent, ok := f.remoteManifestAt(t, f.slot)
	if want := []string{"a.txt", "b.txt", "o.txt"}; !ok || !slices.Equal(sent, want) {
		t.Fatalf("request manifest = %q (stored %v), want %q", sent, ok, want)
	}
	if len(f.tr.specs) != 1 {
		t.Fatalf("pushes = %d, want 1", len(f.tr.specs))
	}
	spec := f.tr.specs[0]
	wantSpec := sshx.PushSpec{
		Tree:        filepath.Join(f.exportDir(), "tree"),
		Repo:        f.root,
		GitOverride: filepath.Join(f.exportDir(), "git"),
		Dest:        f.slot,
	}
	if ex := slices.Sorted(slices.Values(spec.Excludes)); !slices.Equal(ex, []string{"/.env", "/skip"}) {
		t.Errorf("excludes = %q, want [/.env /skip]", ex)
	}
	spec.Excludes = nil
	if !reflect.DeepEqual(spec, wantSpec) {
		t.Errorf("push spec = %+v\nwant %+v", spec, wantSpec)
	}
	if notSent := "[sendaway] not sent (secret-like): .env, skip/x"; !slices.Contains(ownLines(t, out), notSent) {
		t.Errorf("missing %q in:\n%s", notSent, got)
	}
}

func TestCommitRunPullToFetched(t *testing.T) {
	f := newFixture(t)
	f.commit(t)
	out := tempFile(t, "out")
	p := f.slotParams(out, "sh", "-c", "mkdir -p dist && echo built > dist/out.txt")
	p.Project = &config.Project{Pull: []string{"dist"}}
	p.Commit = "HEAD"
	o := Exec(p)
	got := readAll(t, out)
	if o != (Outcome{}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}
	meta, err := runlog.Open(f.state, nil).Latest()
	if err != nil {
		t.Fatal(err)
	}
	dir := runlog.Open(f.state, nil).FetchedDir(meta.ID)
	data, err := os.ReadFile(filepath.Join(dir, "dist", "out.txt"))
	if err != nil || string(data) != "built\n" {
		t.Fatalf("fetched dist/out.txt = %q, %v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(f.root, "dist")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a commit run wrote into the work tree: %v", err)
	}
	if want := "[sendaway] pulled files are in " + dir; !slices.Contains(ownLines(t, out), want) {
		t.Errorf("missing %q in:\n%s", want, got)
	}
}

func TestCommitRunNoFallback(t *testing.T) {
	f := newFixture(t)
	f.commit(t)
	tr := &scriptTransport{stderr: connRefused, code: sshLost}

	out := tempFile(t, "out")
	p := f.slotParams(out, "true")
	p.Transport = tr
	p.Commit = "HEAD"
	o := Exec(p)
	got := readAll(t, out)
	if o != (Outcome{Code: ExitFailure}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}
	reason := "testhost unreachable (Connection refused); a --commit run does not fall back to a local run"
	if lastLine(got) != linePrefix+reason {
		t.Fatalf("last line = %q, want %q", lastLine(got), linePrefix+reason)
	}
	meta, err := runlog.Open(f.state, nil).Latest()
	if err != nil {
		t.Fatal(err)
	}
	if meta.Code != ExitFailure || meta.Error != reason {
		t.Errorf("meta code %d, error %q", meta.Code, meta.Error)
	}

	normal := f.slotParams(tempFile(t, "normal"), "true")
	normal.Transport = tr
	if o := Exec(normal); o != (Outcome{Local: true}) {
		t.Errorf("a normal run must still fall back: %+v", o)
	}
}

func TestCommitRunMeta(t *testing.T) {
	f := newFixture(t)
	first := f.commit(t)
	f.write(t, "o.txt", "o\n")

	lockPath := export.LockPath(f.state, export.Key(f.slot))
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := lock.Acquire(context.Background(), lockPath, []byte(`{}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := tempFile(t, "out")
	p := f.slotParams(out, "cat", ".git/HEAD")
	p.Commit = "HEAD"
	p.Overlays = []string{"o.txt"}
	done := make(chan Outcome, 1)
	go func() { done <- Exec(p) }()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(readAll(t, out), "waiting for lock") {
		if time.Now().After(deadline) {
			_ = l.Release()
			t.Fatalf("the run never waited for the local lock:\n%s", readAll(t, out))
		}
		time.Sleep(20 * time.Millisecond)
	}
	// HEAD moves while the run waits; the run keeps the commit it resolved.
	f.write(t, "later.txt", "l\n")
	f.git(t, "add", "later.txt")
	f.commit(t)
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	o := <-done
	got := readAll(t, out)
	if o != (Outcome{}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}
	if _, other := split(got); !slices.Equal(other, []string{first}) {
		t.Errorf("host HEAD = %q, want %s", other, first)
	}
	meta, err := runlog.Open(f.state, nil).Latest()
	if err != nil {
		t.Fatal(err)
	}
	if meta.Commit != first || !slices.Equal(meta.Overlays, []string{"o.txt"}) || meta.Fingerprint != "" {
		t.Errorf("meta commit %q, overlays %q, fingerprint %q; want %s, [o.txt], empty", meta.Commit, meta.Overlays, meta.Fingerprint, first)
	}
}

func TestCommitRunCwdMissing(t *testing.T) {
	f := newFixture(t)
	f.write(t, ".gitignore", "build/\n")
	f.git(t, "add", ".gitignore")
	sha := f.commit(t)
	f.write(t, "newdir/f.txt", "f\n")
	if err := os.MkdirAll(filepath.Join(f.root, "build"), 0o750); err != nil {
		t.Fatal(err)
	}

	t.Run("unignored files", func(t *testing.T) {
		out := tempFile(t, "out")
		p := f.slotParams(out, "pwd")
		p.Commit = "HEAD"
		p.Cwd = filepath.Join(f.root, "newdir")
		o := Exec(p)
		got := readAll(t, out)
		if o != (Outcome{Code: ExitFailure}) {
			t.Fatalf("outcome = %+v\n%s", o, got)
		}
		if want := linePrefix + "cwd newdir does not exist in commit " + sha[:12]; lastLine(got) != want {
			t.Fatalf("last line = %q, want %q", lastLine(got), want)
		}
	})
	t.Run("ignored", func(t *testing.T) {
		out := tempFile(t, "out")
		p := f.slotParams(out, "pwd")
		p.Commit = "HEAD"
		p.Cwd = filepath.Join(f.root, "build")
		o := Exec(p)
		got := readAll(t, out)
		if o != (Outcome{}) {
			t.Fatalf("outcome = %+v\n%s", o, got)
		}
		if _, other := split(got); !slices.Equal(other, []string{filepath.Join(f.slot, "build")}) {
			t.Errorf("command ran in %q, want %s", other, filepath.Join(f.slot, "build"))
		}
	})
}

func TestLabelInRequest(t *testing.T) {
	f := newFixture(t)
	out := tempFile(t, "out")
	p := f.params(out, "sh", "-c", "cat '"+filepath.Join(f.hostState(f.root), "lock")+"'; echo")
	p.Label = "make test*"
	o := Exec(p)
	got := readAll(t, out)
	if o != (Outcome{}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}
	_, other := split(got)
	var holder struct {
		Run   string `json:"run"`
		Label string `json:"label"`
	}
	if len(other) != 1 || json.Unmarshal([]byte(other[0]), &holder) != nil {
		t.Fatalf("remote lock holder = %q", other)
	}
	meta, err := runlog.Open(f.state, nil).Latest()
	if err != nil {
		t.Fatal(err)
	}
	if holder.Run != meta.ID || holder.Label != "make test*" {
		t.Errorf("holder run %q, label %q; want %s, \"make test*\"", holder.Run, holder.Label, meta.ID)
	}
}

func TestStartLineRunID(t *testing.T) {
	f := newFixture(t)
	out := tempFile(t, "out")
	o := f.runRemote(out, out, nil, "true")
	got := readAll(t, out)
	if o != (Outcome{}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}
	var start []string
	for _, l := range ownLines(t, out) {
		if m := startRe.FindStringSubmatch(l); m != nil {
			start = m
		}
	}
	if start == nil {
		t.Fatalf("no start line:\n%s", got)
	}
	trailer := trailerRe.FindStringSubmatch(lastLine(got))
	if trailer == nil || trailer[1] != start[1] {
		t.Fatalf("start line names run %s, trailer %q", start[1], lastLine(got))
	}
}

func TestInfoFrameRejectedInExec(t *testing.T) {
	f := newFixture(t)
	out := tempFile(t, "out")
	p := f.params(out, "true")
	p.Transport = &scriptTransport{stdout: frames(t, frame(proto.TypeInfo, `{"cpus":1}`)), hold: true}
	o := Exec(p)
	got := readAll(t, out)
	if o != (Outcome{Code: ExitFailure}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}
	if want := "[sendaway] protocol error from remote-exec: unexpected frame type 0x07"; !slices.Contains(ownLines(t, out), want) {
		t.Fatalf("missing %q in:\n%s", want, got)
	}
}

func TestForgetRemovesExport(t *testing.T) {
	f := newFixture(t)
	f.commit(t)
	commitRun := func(t *testing.T) {
		t.Helper()
		out := tempFile(t, "run")
		p := f.slotParams(out, "true")
		p.Commit = "HEAD"
		if o := Exec(p); o != (Outcome{}) {
			t.Fatalf("commit run outcome = %+v\n%s", o, readAll(t, out))
		}
		if _, err := os.Stat(f.exportDir()); err != nil {
			t.Fatalf("no export after a commit run: %v", err)
		}
	}
	forget := func(out *os.File) Outcome {
		return Forget(Params{Root: f.root, Remote: f.slot, Slot: 1, Host: testHost, Version: "test", Stderr: out, Transport: f.tr}, f.state)
	}

	t.Run("removed", func(t *testing.T) {
		commitRun(t)
		out := tempFile(t, "forget")
		if o := forget(out); o != (Outcome{}) {
			t.Fatalf("forget outcome = %+v\n%s", o, readAll(t, out))
		}
		if _, err := os.Lstat(f.exportDir()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("export left after forget: %v", err)
		}
	})
	t.Run("in use", func(t *testing.T) {
		commitRun(t)
		l, err := lock.Acquire(context.Background(), export.LockPath(f.state, export.Key(f.slot)), []byte(`{}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Release() }()
		out := tempFile(t, "forget")
		if o := forget(out); o != (Outcome{}) {
			t.Fatalf("forget outcome = %+v\n%s", o, readAll(t, out))
		}
		if want := linePrefix + "local export in use; left in place: " + f.exportDir(); lastLine(readAll(t, out)) != want {
			t.Errorf("last line = %q, want %q", lastLine(readAll(t, out)), want)
		}
		if _, err := os.Stat(f.exportDir()); err != nil {
			t.Errorf("export removed while its lock was held: %v", err)
		}
	})
}

func TestCommitRunVanished(t *testing.T) {
	cases := []struct {
		name   string
		commit string
		result sshx.PushResult
		want   Outcome
		line   string
	}{
		{"commit tree", "HEAD", sshx.PushResult{VanishedTree: true}, Outcome{Code: ExitFailure}, "sync failed: files vanished from the export"},
		{"commit git", "HEAD", sshx.PushResult{VanishedGit: true}, Outcome{}, "some files vanished during sync"},
		{"normal tree", "", sshx.PushResult{VanishedTree: true}, Outcome{}, "some files vanished during sync"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.commit(t)
			f.tr.result = tc.result
			out := tempFile(t, "out")
			p := f.slotParams(out, "touch", "ran")
			p.Commit = tc.commit
			o := Exec(p)
			got := readAll(t, out)
			if o != tc.want {
				t.Fatalf("outcome = %+v, want %+v\n%s", o, tc.want, got)
			}
			if !slices.Contains(ownLines(t, out), linePrefix+tc.line) {
				t.Fatalf("missing %q in:\n%s", tc.line, got)
			}
			_, err := os.Stat(filepath.Join(f.slot, "ran"))
			if ran := err == nil; ran != (tc.want == Outcome{}) {
				t.Errorf("command ran = %v (%v)", ran, err)
			}
		})
	}
}

func TestCommitRunOverlayLine(t *testing.T) {
	f := newFixture(t)
	sha := f.commit(t)
	for i := range 7 {
		f.write(t, "ov/"+strconv.Itoa(i), "x")
	}
	for i := range 5 {
		f.write(t, "five/"+strconv.Itoa(i), "x")
	}
	cases := []struct {
		name     string
		overlays []string
		want     string
	}{
		{"none", nil, "commit " + sha[:12]},
		{"five", []string{"five"}, "commit " + sha[:12] + " with overlays: five/0, five/1, five/2, five/3, five/4"},
		{"seven", []string{"ov"}, "commit " + sha[:12] + " with overlays: ov/0, ov/1, ov/2, ov/3, ov/4, and 2 more"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := tempFile(t, "out")
			p := f.slotParams(out, "true")
			p.Commit = "HEAD"
			p.Overlays = tc.overlays
			o := Exec(p)
			got := readAll(t, out)
			if o != (Outcome{}) {
				t.Fatalf("outcome = %+v\n%s", o, got)
			}
			own := ownLines(t, out)
			i := slices.IndexFunc(own, startRe.MatchString)
			if i < 0 || i+1 >= len(own) {
				t.Fatalf("no start line followed by another:\n%s", got)
			}
			if own[i+1] != linePrefix+tc.want {
				t.Fatalf("line after start = %q\nwant %q", own[i+1], linePrefix+tc.want)
			}
		})
	}
}

func TestPruneExportsFailureContinues(t *testing.T) {
	f := newFixture(t)
	if err := os.WriteFile(filepath.Join(f.state, "exports"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := tempFile(t, "out")
	o := f.runRemote(out, out, nil, "true")
	got := readAll(t, out)
	if o != (Outcome{}) {
		t.Fatalf("outcome = %+v\n%s", o, got)
	}
	if !strings.HasPrefix(lastLine(got), linePrefix+"prune exports: ") {
		t.Fatalf("last line = %q, want a prune exports failure", lastLine(got))
	}
	meta, err := runlog.Open(f.state, nil).Latest()
	if err != nil {
		t.Fatal(err)
	}
	if meta.Code != 0 || meta.Error != "" {
		t.Errorf("meta code %d, error %q", meta.Code, meta.Error)
	}
}
