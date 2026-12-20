package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/libraz/sendaway/internal/config"
	"github.com/libraz/sendaway/internal/proto"
	"github.com/libraz/sendaway/internal/run"
	"github.com/libraz/sendaway/internal/runlog"
	"github.com/libraz/sendaway/internal/sshx"
)

// touch creates each name (and its parents) under dir.
func touch(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		p := filepath.Join(dir, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func resolvedTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInitDetects(t *testing.T) {
	tests := []struct {
		name    string
		files   []string
		remote  [][]string
		local   [][]string
		prepare []prepareRule
	}{
		{name: "empty"},
		{
			name:   "makefile and cmake",
			files:  []string{"Makefile", "CMakeLists.txt"},
			remote: [][]string{{"make"}, {"cmake"}, {"ctest"}},
			local:  [][]string{{"make", "format"}, {"make", "fmt"}, {"make", "format-check"}, {"make", "lint"}},
		},
		{
			name:   "go",
			files:  []string{"go.mod"},
			remote: [][]string{{"go", "test"}, {"go", "build"}, {"go", "vet"}},
		},
		{
			name:   "package.json alone is not enough",
			files:  []string{"package.json"},
			remote: nil,
		},
		{
			name:    "yarn",
			files:   []string{"package.json", "yarn.lock"},
			remote:  [][]string{{"yarn", "test"}, {"yarn", "build"}},
			local:   [][]string{{"yarn", "install"}, {"yarn", "add"}, {"yarn", "remove"}, {"yarn", "dev"}, {"yarn", "lint"}, {"yarn", "format"}},
			prepare: []prepareRule{{[]string{"yarn.lock", "package.json"}, []string{"yarn", "install", "--immutable"}}},
		},
		{
			name:    "pnpm",
			files:   []string{"package.json", "pnpm-lock.yaml"},
			remote:  [][]string{{"pnpm", "test"}, {"pnpm", "build"}},
			local:   [][]string{{"pnpm", "install"}, {"pnpm", "add"}, {"pnpm", "remove"}, {"pnpm", "dev"}},
			prepare: []prepareRule{{[]string{"pnpm-lock.yaml", "package.json"}, []string{"pnpm", "install", "--frozen-lockfile"}}},
		},
		{
			name:    "bun",
			files:   []string{"package.json", "bun.lock"},
			remote:  [][]string{{"bun", "test"}, {"bun", "run", "build"}},
			local:   [][]string{{"bun", "install"}, {"bun", "add"}, {"bun", "remove"}, {"bun", "run", "dev"}},
			prepare: []prepareRule{{[]string{"bun.lock", "package.json"}, []string{"bun", "install", "--frozen-lockfile"}}},
		},
		{
			name:   "cargo",
			files:  []string{"Cargo.toml"},
			remote: [][]string{{"cargo", "test"}, {"cargo", "build"}},
			local:  [][]string{{"cargo", "fmt"}, {"cargo", "add"}},
		},
		{
			name:  "mise",
			files: []string{"mise.toml"},
			prepare: []prepareRule{
				{[]string{"mise.toml"}, []string{"mise", "trust", "--yes"}},
				{[]string{"mise.toml"}, []string{"mise", "install"}},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := resolvedTemp(t)
			touch(t, dir, tc.files...)
			d := detect(dir)
			if !reflect.DeepEqual(d, detection{remote: tc.remote, local: tc.local, prepare: tc.prepare}) {
				t.Fatalf("detect = %+v", d)
			}
			cfg, err := config.ParseProject("rendered", []byte(d.render()))
			if err != nil {
				t.Fatalf("rendered file does not parse: %v\n%s", err, d.render())
			}
			if !reflect.DeepEqual(cfg.Remote, tc.remote) || !reflect.DeepEqual(cfg.Local, tc.local) || len(cfg.Prepare) != len(tc.prepare) {
				t.Fatalf("round trip lost rules: %+v", cfg)
			}
			for i, p := range tc.prepare {
				if !slices.Equal(cfg.Prepare[i].When, p.when) || !slices.Equal(cfg.Prepare[i].Run, p.run) {
					t.Fatalf("prepare[%d] = %+v, want %+v", i, cfg.Prepare[i], p)
				}
			}
		})
	}

	t.Run("refuses to overwrite", func(t *testing.T) {
		dir := resolvedTemp(t)
		touch(t, dir, "Makefile")
		var out bytes.Buffer
		if err := initIn(&out, dir); err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(filepath.Join(dir, config.ProjectFile))
		if err := initIn(&out, dir); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("second init: %v", err)
		}
		after, _ := os.ReadFile(filepath.Join(dir, config.ProjectFile))
		if !bytes.Equal(before, after) {
			t.Fatal("existing file was modified")
		}
	})
}

func TestWhich(t *testing.T) {
	root := resolvedTemp(t)
	home := filepath.Join(root, "home")
	repo := filepath.Join(home, "proj")
	sub := filepath.Join(repo, "sub")
	for _, d := range []string{sub, filepath.Join(root, "bare")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	yml := "remote:\n  - [make]\nlocal:\n  - [make, format]\nenv: [MYAPP_*, MY_TOKEN]\n"
	if err := os.WriteFile(filepath.Join(repo, config.ProjectFile), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SENDAWAY_PASSTHROUGH", "")
	user := &config.User{
		Host:   "default-host",
		Routes: []config.Route{{Path: repo, Host: "proj-host"}},
	}
	environ := []string{"CI=1", "MYAPP_MODE=fast", "MYAPP_PATH=/opt/homebrew/bin", "MY_TOKEN=s3cret", "HOME=" + home, "GITHUB_TOKEN=x"}

	run := func(cwd string, argv ...string) string {
		var out bytes.Buffer
		if err := which(&out, argv, cwd, user, environ, home); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	const tail = "(commands started by a local run stay local)\n"

	got := run(sub, "make", "test")
	for _, want := range []string{
		"decision: remote (matches remote rule [make])",
		"config:   " + filepath.Join(repo, config.ProjectFile),
		"host:     proj-host",
		"env forwarded: CI, MYAPP_MODE",
		"MY_TOKEN (secret-like name)",
		"MYAPP_PATH (Mac-specific value)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "GITHUB_TOKEN") || strings.Contains(got, "s3cret") {
		t.Errorf("unrequested or secret value shown:\n%s", got)
	}
	if !strings.HasSuffix(got, tail) {
		t.Errorf("missing closing note:\n%s", got)
	}

	if got := run(sub, "make", "format"); !strings.Contains(got, "decision: local (matches local rule [make, format])") {
		t.Errorf("local rule:\n%s", got)
	}
	if got := run(sub, "ls"); !strings.Contains(got, "decision: local (no rule matches)") {
		t.Errorf("no rule:\n%s", got)
	}
	got = run(filepath.Join(root, "bare"), "make")
	if !strings.Contains(got, "decision: local (.sendaway.yml not found") || strings.Contains(got, "host:") || !strings.HasSuffix(got, tail) {
		t.Errorf("no config:\n%s", got)
	}

	// The slot is chosen only where a host copy is used, so a stale value
	// cannot break a command that stays local.
	t.Setenv("SENDAWAY_SLOT", "3")
	if got := run(sub, "make", "format"); !strings.Contains(got, "decision: local (matches local rule [make, format])") {
		t.Errorf("local rule with an unenabled slot:\n%s", got)
	}
	t.Setenv("SENDAWAY_SLOT", "")

	t.Setenv("SENDAWAY_PASSTHROUGH", "1")
	if got := run(sub, "make"); !strings.Contains(got, "decision: local (SENDAWAY_PASSTHROUGH is set)") {
		t.Errorf("passthrough:\n%s", got)
	}
}

func TestDoctorPathHead(t *testing.T) {
	root := resolvedTemp(t)
	shimDir := filepath.Join(root, "shims")
	other := filepath.Join(root, "other")
	for _, d := range []string{shimDir, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{filepath.Join(shimDir, "make"), filepath.Join(other, "make"), filepath.Join(other, "go")} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	list := func(dirs ...string) string { return strings.Join(dirs, string(os.PathListSeparator)) }

	if f := pathHead("make", shimDir, list(shimDir, other)); !f.ok {
		t.Errorf("shim first: %v", f)
	}
	if f := pathHead("make", shimDir, list(root, shimDir, other)); !f.ok {
		t.Errorf("shim first hit after a dir without the command: %v", f)
	}
	f := pathHead("make", shimDir, list(other, shimDir))
	if f.ok || !strings.Contains(f.text, filepath.Join(other, "make")) {
		t.Errorf("shim second: %v", f)
	}
	if f := pathHead("make", shimDir, list(root)); f.ok || !strings.Contains(f.text, "add "+shimDir) {
		t.Errorf("shim absent from PATH: %v", f)
	}
	if f := pathHead("make", shimDir, list(other, "/nonexistent")); f.ok {
		t.Errorf("unexpected ok: %v", f)
	}

	state := t.TempDir()
	if f := cmFinding(state); !f.ok {
		t.Errorf("no cm dir: %v", f)
	}
	cm := filepath.Join(state, "cm")
	if err := os.Mkdir(cm, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cm, 0o755); err != nil { // Mkdir is subject to the umask
		t.Fatal(err)
	}
	if f := cmFinding(state); f.ok {
		t.Errorf("cm mode 0755 accepted: %v", f)
	}
	if err := os.Chmod(cm, 0o700); err != nil {
		t.Fatal(err)
	}
	if f := cmFinding(state); !f.ok {
		t.Errorf("cm mode 0700: %v", f)
	}

	v, err := sshx.ParseRsyncVersion("rsync  version 3.5.1  protocol version 33\n")
	if f := rsyncFinding(v, err); !f.ok || !strings.Contains(f.text, "3.5.1") {
		t.Errorf("rsync 3.5.1: %v", f)
	}
	v, err = sshx.ParseRsyncVersion("openrsync: protocol version 29\nrsync version 2.6.9 compatible\n")
	if f := rsyncFinding(v, err); f.ok {
		t.Errorf("openrsync accepted: %v", f)
	}

	if f := silentFinding("h", ""); !f.ok {
		t.Errorf("silent stdout: %v", f)
	}
	if f := silentFinding("h", "Welcome!\n"); f.ok {
		t.Errorf("noisy stdout accepted: %v", f)
	}
	if h := connectHint("h", "Host key verification failed."); !strings.Contains(h, "ssh h") {
		t.Errorf("hint = %q", h)
	}
	if h := connectHint("h", "Permission denied"); h != "" {
		t.Errorf("hint = %q", h)
	}
	now := time.Unix(1000, 0)
	if f := skewFinding("h", 1001, now); !f.ok {
		t.Errorf("1s skew: %v", f)
	}
	if f := skewFinding("h", 1010, now); f.ok {
		t.Errorf("10s skew accepted: %v", f)
	}
	if f := versionFinding("h", fmt.Sprintf("sendaway 1.2.3\nprotocol %d\n", proto.Protocol)); !f.ok {
		t.Errorf("version: %v", f)
	}
	if f := versionFinding("h", fmt.Sprintf("sendaway 1.2.3\nprotocol %d\n", proto.Protocol+1)); f.ok {
		t.Errorf("protocol mismatch accepted: %v", f)
	}
	if f := versionFinding("h", "bash: sendaway: command not found"); f.ok {
		t.Errorf("missing sendaway accepted: %v", f)
	}
	if f := toolFinding("h", "/usr/bin/make"); f.String() != "ok    h: /usr/bin/make" {
		t.Errorf("found tool: %q", f)
	}
	if f := toolFinding("h", "bun: not found"); !f.ok || f.String() != "warn  h: bun: not found; a run that sends bun here fails" {
		t.Errorf("missing tool must warn without failing: %q (ok %v)", f, f.ok)
	}
}

func TestCPUFinding(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want string
		ok   bool
	}{
		{"valid", "40\n0.52\n", "ok    h: 40 CPUs, load 0.52", true},
		{"load as given", "4\n12.00\n", "ok    h: 4 CPUs, load 12.00", true},
		{"garbage", "nproc: command not found\n", "FAIL  h: could not read the CPU count (\"nproc: command not found\")", false},
		{"empty", "", "FAIL  h: could not read the CPU count (\"\")", false},
		{"zero CPUs", "0\n0.10\n", "FAIL  h: could not read the CPU count (\"0\\n0.10\")", false},
		{"missing load", "8\n", "FAIL  h: could not read the CPU count (\"8\")", false},
		{"non-numeric load", "8\nabc\n", "FAIL  h: could not read the CPU count (\"8\\nabc\")", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := cpuFinding("h", tc.out)
			if f.String() != tc.want || f.ok != tc.ok {
				t.Fatalf("got %q (ok %v), want %q (ok %v)", f, f.ok, tc.want, tc.ok)
			}
		})
	}
}

func TestDiskFinding(t *testing.T) {
	const df = "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/vda1 104857600 52428800 %d 50%% /\n"
	out := func(kib int64) string {
		return "/srv/build\n" + strings.Replace(df, "%d", strconv.FormatInt(kib, 10), 1)
	}
	cases := []struct {
		name    string
		out     string
		minFree int64
		want    string
		ok      bool
	}{
		{"above min", out(30 << 20), 20 << 30, "ok    h: 30.0 GiB free at /srv/build (min_free 20.0 GiB)", true},
		{"equal to min", out(20 << 20), 20 << 30, "ok    h: 20.0 GiB free at /srv/build (min_free 20.0 GiB)", true},
		{"below min", out(5 << 20), 20 << 30, "warn  h: 5.0 GiB free at /srv/build (min_free 20.0 GiB)", true},
		{"check off", out(1 << 10), 0, "ok    h: 1.0 MiB free at /srv/build (min_free off)", true},
		{"empty output", "", 20 << 30, "FAIL  h: cannot read free space (\"\")", false},
		{"missing df line", "/srv/build\n", 20 << 30, "FAIL  h: cannot read free space (\"/srv/build\")", false},
		{"non-numeric", "/srv/build\nhdr\na b c x d e\n", 20 << 30, "FAIL  h: cannot read free space (\"/srv/build\\nhdr\\na b c x d e\")", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := diskFinding("h", tc.minFree, tc.out)
			if f.String() != tc.want || f.ok != tc.ok {
				t.Fatalf("got %q (ok %v), want %q (ok %v)", f, f.ok, tc.want, tc.ok)
			}
		})
	}
}

func TestDuration(t *testing.T) {
	if got := duration(35_312); got != "35.3s" {
		t.Errorf("duration = %q", got)
	}
	if got := syncDuration(64); got != "0.06s" {
		t.Errorf("sync = %q", got)
	}
}

func TestShellArgv(t *testing.T) {
	state, err := os.MkdirTemp("/tmp", "sa-") //nolint:usetesting // t.TempDir exceeds the ssh control path limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	c := &sshx.Client{Host: "h", StateDir: state}
	argv, err := shellArgv(c, "/Users/a b/it's")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if strings.Contains(joined, "BatchMode") || slices.Contains(argv, "-T") || !slices.Contains(argv, "-t") {
		t.Errorf("argv = %q", argv)
	}
	if last := argv[len(argv)-1]; last != `cd '/Users/a b/it'"'"'s' && exec "$SHELL" -l` {
		t.Errorf("remote command = %q", last)
	}
}

func TestShimOverheadNoMatch(t *testing.T) {
	if raceEnabled {
		t.Skip("startup time is measured without -race; see make test")
	}
	const runs = 50
	if _, err := os.Stat("/usr/bin/true"); err != nil {
		t.Skip("/usr/bin/true not available")
	}
	tmp := resolvedTemp(t)
	bin := filepath.Join(tmp, "sendaway")
	build := exec.Command("go", "build", "-o", bin, "./cmd/sendaway")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	home := filepath.Join(tmp, "home")
	work := filepath.Join(home, "work")
	shimDir := filepath.Join(tmp, "shims")
	for _, d := range []string{work, shimDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	yml := "remote:\n  - [make]\n  - [cmake, --build]\nlocal:\n  - [make, format]\n"
	if err := os.WriteFile(filepath.Join(work, config.ProjectFile), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(shimDir, "true")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	shimmedEnv := []string{"HOME=" + home, "PATH=" + shimDir + string(os.PathListSeparator) + "/usr/bin:/bin"}
	directEnv := []string{"HOME=" + home, "PATH=/usr/bin:/bin"}

	timeRun := func(name string, env []string) time.Duration {
		cmd := exec.Command(name)
		cmd.Dir = work
		cmd.Env = env
		start := time.Now()
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return time.Since(start)
	}
	for range 3 {
		timeRun(link, shimmedEnv)
		timeRun("/usr/bin/true", directEnv)
	}
	shimmed := make([]time.Duration, 0, runs)
	direct := make([]time.Duration, 0, runs)
	for range runs {
		shimmed = append(shimmed, timeRun(link, shimmedEnv))
		direct = append(direct, timeRun("/usr/bin/true", directEnv))
	}
	diff := p50(shimmed) - p50(direct)
	t.Logf("shim p50=%v direct p50=%v diff=%v", p50(shimmed), p50(direct), diff)
	if diff >= 15*time.Millisecond {
		t.Fatalf("overhead %v >= 15ms", diff)
	}
}

func p50(d []time.Duration) time.Duration {
	s := slices.Clone(d)
	slices.Sort(s)
	return s[len(s)/2]
}

func TestSelectSlot(t *testing.T) {
	tests := []struct {
		value string
		slots int
		want  int
		err   string
	}{
		{"", 0, 0, ""},
		{"", 2, 0, ""},
		{"0", 0, 0, ""},
		{"1", 2, 1, ""},
		{"2", 2, 2, ""},
		{"3", 2, 0, "SENDAWAY_SLOT=3 is not enabled: slots is 2 in .sendaway.yml"},
		{"1", 0, 0, "SENDAWAY_SLOT=1 is not enabled: slots is 0 in .sendaway.yml"},
		{"-1", 2, 0, `SENDAWAY_SLOT="-1" is not a slot number`},
		{"a", 2, 0, `SENDAWAY_SLOT="a" is not a slot number`},
	}
	for _, tt := range tests {
		got, err := selectSlot(tt.value, tt.slots)
		var msg string
		if err != nil {
			msg = err.Error()
		}
		if got != tt.want || msg != tt.err {
			t.Errorf("selectSlot(%q, %d) = %d, %q; want %d, %q", tt.value, tt.slots, got, msg, tt.want, tt.err)
		}
	}
	if got := slotRoot("/p/app", 0); got != "/p/app" {
		t.Errorf("slotRoot 0 = %q", got)
	}
	if got := slotRoot("/p/app", 2); got != "/p/app.slot-2" {
		t.Errorf("slotRoot 2 = %q", got)
	}
}

// fakeRuns is a runSource over a fixed, newest-first list.
type fakeRuns []runlog.Meta

func (f fakeRuns) List() ([]runlog.Meta, error) { return f, nil }

func (f fakeRuns) Get(id string) (runlog.Meta, error) {
	if !regexp.MustCompile(`^r-[0-9]{8}-[0-9]{6}-[0-9a-f]{4}$`).MatchString(id) {
		return runlog.Meta{}, fmt.Errorf("invalid run id %q", id)
	}
	for _, m := range f {
		if m.ID == id {
			return m, nil
		}
	}
	return runlog.Meta{}, fmt.Errorf("run %q not found", id)
}

func TestSelectRun(t *testing.T) {
	const root = "/p/app"
	const (
		idA      = "r-20261220-100000-aaaa"
		idB      = "r-20261220-100001-bbbb"
		idC      = "r-20261220-100002-cccc"
		idA2     = "r-20261220-100003-dddd"
		idAbsent = "r-20261220-100009-eeee"
	)
	tests := []struct {
		name      string
		id        string // "", "A", "B", "C", "missing" or a literal id
		records   string // empty, this-only, other-only, both, b-only, a2
		matchSlot bool
		slot      int
		want      string // run name (A, B, ...) when no error
		wantErr   string // substring of the error
	}{
		{"1", "A", "both", true, 0, "A", ""},
		{"2", "", "empty", false, 0, "", "no runs recorded for this project"},
		{"3", "B", "both", false, 2, "B", ""},
		{"4", "B", "both", true, 0, "", "ran in slot 2, not slot 0"},
		{"5", "A", "both", false, 2, "A", ""},
		{"6", "", "this-only", true, 2, "A", ""},
		{"7", "C", "both", true, 0, "", `belongs to "/p/other", not this project`},
		{"8", "C", "both", false, 2, "", "belongs to"},
		{"9", "", "other-only", true, 0, "", "no runs recorded for this project"},
		{"10", "", "both", false, 2, "B", ""},
		{"11", "", "other-only", false, 2, "", "no runs recorded for this project"},
		{"12", "", "this-only", true, 0, "A", ""},
		{"13", "", "this-only", false, 0, "B", ""},
		{"14", "", "empty", true, 2, "", "no runs recorded for slot 2 of this project"},

		{"malformed other-only F 2", "../x", "other-only", false, 2, "", `invalid run id "../x"`},
		{"malformed both T 0", "../x", "both", true, 0, "", `invalid run id "../x"`},
		{"malformed this-only F 2", "../x", "this-only", false, 2, "", `invalid run id "../x"`},
		{"malformed empty F 0", "../x", "empty", false, 0, "", `invalid run id "../x"`},
		{"missing this-only F 0", "missing", "this-only", false, 0, "", `run "r-20261220-100009-eeee" not found`},
		{"missing empty F 0", "missing", "empty", false, 0, "", "not found"},
		{"missing this-only T 2", "missing", "this-only", true, 2, "", "not found"},
		{"missing other-only T 2", "missing", "other-only", true, 2, "", "not found"},
		{"missing both T 2", "missing", "both", true, 2, "", "not found"},

		{"15", "", "b-only", true, 0, "", "no runs recorded for the main copy of this project (latest run is in slot 2; set SENDAWAY_SLOT=2)"},
		{"15 unset hint", "", "b-only", true, 2, "", "no runs recorded for slot 2 of this project (latest run is in slot 0; unset SENDAWAY_SLOT)"},
		{"16", "A", "a2", true, 0, "", "is not the latest run of this copy"},
		{"17", "A", "a2", false, 0, "A", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			other := 2
			if tt.slot == 2 {
				other = 0
			}
			if tt.name == "15 unset hint" {
				other = 0
			}
			a := runlog.Meta{ID: idA, Root: root, Slot: tt.slot}
			b := runlog.Meta{ID: idB, Root: root, Slot: other}
			c := runlog.Meta{ID: idC, Root: "/p/other"}
			a2 := runlog.Meta{ID: idA2, Root: root, Slot: tt.slot}
			var runs fakeRuns
			switch tt.records {
			case "this-only":
				runs = fakeRuns{b, a}
			case "other-only":
				runs = fakeRuns{c}
			case "both":
				runs = fakeRuns{c, b, a}
			case "b-only":
				runs = fakeRuns{b}
			case "a2":
				runs = fakeRuns{a2, a}
			}
			id := map[string]string{"": "", "A": idA, "B": idB, "C": idC, "missing": idAbsent}[tt.id]
			if id == "" && tt.id != "" {
				id = tt.id
			}
			got, err := selectRun(runs, id, root, tt.slot, tt.matchSlot)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("selectRun error = %v; want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("selectRun: %v", err)
			}
			want := map[string]string{"A": idA, "B": idB}[tt.want]
			if got.ID != want {
				t.Errorf("selectRun = %s; want %s (%s)", got.ID, want, tt.want)
			}
		})
	}
}

func TestSplitRunFlag(t *testing.T) {
	tests := []struct {
		args []string
		id   string
		rest []string
		err  string
	}{
		{nil, "", nil, ""},
		{[]string{"a", "b"}, "", []string{"a", "b"}, ""},
		{[]string{"--run"}, "", nil, "usage error: --run needs a run id"},
		{[]string{"--run", "r-1"}, "r-1", []string{}, ""},
		{[]string{"--run", "r-1", "a", "b"}, "r-1", []string{"a", "b"}, ""},
		{[]string{"--run", "--help"}, "--help", []string{}, ""},
		{[]string{"--run", ""}, "", []string{}, ""},
		{[]string{"a", "--run", "r-1"}, "", []string{"a", "--run", "r-1"}, ""},
		{[]string{"--run=r-1", "a"}, "", []string{"--run=r-1", "a"}, ""},
	}
	for _, tt := range tests {
		id, rest, err := splitRunFlag(tt.args)
		var msg string
		if err != nil {
			msg = err.Error()
		}
		if id != tt.id || msg != tt.err || !slices.Equal(rest, tt.rest) {
			t.Errorf("splitRunFlag(%q) = %q, %q, %q; want %q, %q, %q", tt.args, id, rest, msg, tt.id, tt.rest, tt.err)
		}
	}
}

func TestParseRunFlags(t *testing.T) {
	const twoArgs = " (write --commit <rev> / --overlay <path> as two arguments)"
	cases := []struct {
		name     string
		args     []string
		commit   string
		overlays []string
		argv     []string
		err      string
	}{
		{name: "plain", args: []string{"make", "test"}, argv: []string{"make", "test"}},
		{name: "commit", args: []string{"--commit", "HEAD", "make"}, commit: "HEAD", argv: []string{"make"}},
		{name: "overlay before commit", args: []string{"--overlay", "a", "--commit", "X", "make"}, commit: "X", overlays: []string{"a"}, argv: []string{"make"}},
		{name: "repeated overlay", args: []string{"--commit", "X", "--overlay", "a", "--overlay", "b/c", "make"}, commit: "X", overlays: []string{"a", "b/c"}, argv: []string{"make"}},
		{name: "dash value", args: []string{"--commit", "-x", "make"}, commit: "-x", argv: []string{"make"}},
		{name: "empty commit value", args: []string{"--commit", "", "make"}, commit: "", argv: []string{"make"}},
		{name: "double dash ends options", args: []string{"--commit", "X", "--", "--commit", "y"}, commit: "X", argv: []string{"--commit", "y"}},
		{name: "options stop at the command", args: []string{"make", "--commit", "X"}, argv: []string{"make", "--commit", "X"}},
		{name: "commit last", args: []string{"--commit"}, err: "usage error: --commit needs a revision"},
		{name: "overlay last", args: []string{"--commit", "X", "--overlay"}, err: "usage error: --overlay needs a path"},
		{name: "commit twice", args: []string{"--commit", "X", "--commit", "Y", "make"}, err: "usage error: --commit given twice"},
		{name: "overlay without commit", args: []string{"--overlay", "a", "make"}, err: "usage error: --overlay needs --commit"},
		{name: "unknown option", args: []string{"-x", "make"}, err: `usage error: unknown run option "-x"`},
		{name: "misspelled", args: []string{"--comit", "X", "make"}, err: `usage error: unknown run option "--comit"`},
		{name: "commit equals", args: []string{"--commit=HEAD", "make"}, err: `usage error: unknown run option "--commit=HEAD"` + twoArgs},
		{name: "overlay equals", args: []string{"--overlay=a", "make"}, err: `usage error: unknown run option "--overlay=a"` + twoArgs},
		{name: "no command", args: []string{"--commit", "X"}, err: "usage error: run needs a command"},
		{name: "double dash only", args: []string{"--"}, err: "usage error: run needs a command"},
		{name: "empty", args: nil, err: "usage error: run needs a command"},
		{name: "overlay empty", args: []string{"--commit", "X", "--overlay", "", "make"}, err: `usage error: overlay "" is not a clean root-relative path`},
		{name: "overlay absolute", args: []string{"--commit", "X", "--overlay", "/abs", "make"}, err: `usage error: overlay "/abs" is not a clean root-relative path`},
		{name: "overlay dotdot", args: []string{"--commit", "X", "--overlay", "a/../b", "make"}, err: `usage error: overlay "a/../b" is not a clean root-relative path`},
		{name: "overlay dot slash", args: []string{"--commit", "X", "--overlay", "./a", "make"}, err: `usage error: overlay "./a" is not a clean root-relative path`},
		{name: "overlay trailing slash", args: []string{"--commit", "X", "--overlay", "a/", "make"}, err: `usage error: overlay "a/" is not a clean root-relative path`},
		{name: "overlay dot", args: []string{"--commit", "X", "--overlay", ".", "make"}, err: `usage error: overlay "." is not a clean root-relative path`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o, argv, err := parseRunFlags(tc.args)
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if o.commit != tc.commit || o.haveCommit != (tc.commit != "" || tc.name == "empty commit value") {
				t.Errorf("commit = %q (given %v)", o.commit, o.haveCommit)
			}
			if !slices.Equal(o.overlays, tc.overlays) || !slices.Equal(argv, tc.argv) {
				t.Errorf("overlays %q argv %q, want %q %q", o.overlays, argv, tc.overlays, tc.argv)
			}
		})
	}
}

func TestRenderPs(t *testing.T) {
	const now = 1_000_000_000
	rep := &proto.PsReport{
		NowUnixMs: now, CPUs: 32, Load: "18.20",
		Copies: []proto.PsCopy{
			{Root: "/Users/alice/Projects/formulon.slot-2", Held: true, Run: "r-20261220-101500-ab12", StartedUnixMs: now - 724_000, Label: "make test", Status: "stage 4/12: ctest"},
			{Root: "/srv/b", Held: true, StartedUnixMs: now - 3_605_000},
			{Root: "/srv/idle", UsedUnixMs: now - 3*3600_000},
			{Root: "/srv/gone", UsedUnixMs: now - 48*3600_000, Missing: true},
		},
	}
	table := "RUN                     ELAPSED  COMMAND    COPY                                   STATUS\n" +
		"r-20261220-101500-ab12  12m4s    make test  /Users/alice/Projects/formulon.slot-2  stage 4/12: ctest\n" +
		"-                       1h0m5s   -          /srv/b                                 -\n"
	idle := "idle copies:\n" +
		"LAST USED  COPY\n" +
		"3h ago     /srv/idle\n" +
		"2d ago     /srv/gone (missing)\n"
	render := func(r *proto.PsReport, all bool) string {
		var b bytes.Buffer
		renderPs(&b, "amz-build01", r, all)
		return b.String()
	}
	head := "amz-build01: 32 CPUs, load 18.20\n"
	if got := render(rep, false); got != head+table {
		t.Errorf("without --all:\n%s", got)
	}
	if got := render(rep, true); got != head+table+idle {
		t.Errorf("with --all:\n%s", got)
	}
	empty := &proto.PsReport{NowUnixMs: now, CPUs: 4}
	if got := render(empty, true); got != "amz-build01: 4 CPUs, load unknown\nno runs\nno idle copies\n" {
		t.Errorf("empty report:\n%s", got)
	}
	skew := &proto.PsReport{NowUnixMs: now, CPUs: 4, Load: "0.10", Copies: []proto.PsCopy{
		{Root: "/r", Held: true, Run: "r1", StartedUnixMs: now + 5000},
		{Root: "/i", UsedUnixMs: now + 5000},
	}}
	want := "amz-build01: 4 CPUs, load 0.10\n" +
		"RUN  ELAPSED  COMMAND  COPY  STATUS\n" +
		"r1   0s       -        /r    -\n" +
		"idle copies:\n" +
		"LAST USED  COPY\n" +
		"0m ago     /i\n"
	if got := render(skew, true); got != want {
		t.Errorf("clock skew:\n%s", got)
	}
}

func TestLabel(t *testing.T) {
	cfg := &config.Project{Remote: [][]string{{"make", "test*"}, {"go", "test"}}}
	long := strings.Repeat("a", 70)
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"rule as written", []string{"make", "test-all"}, "make test*"},
		{"second rule", []string{"go", "test", "./..."}, "go test"},
		{"basename without rule", []string{"/usr/bin/ctest", "-j4", "secret"}, "ctest"},
		{"no argv", nil, ""},
		{"empty argv0", []string{""}, ""},
		{"cut to 64 bytes", []string{long}, strings.Repeat("a", 64)},
		{"cut at a rune boundary", []string{strings.Repeat("a", 63) + "\u3042"}, strings.Repeat("a", 63)},
		{"control becomes space", []string{"a\x1bb"}, "a b"},
		{"invalid utf8 replaced", []string{"a\xffb"}, "a\uFFFDb"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := label(cfg, tc.argv); got != tc.want {
				t.Errorf("label = %q, want %q", got, tc.want)
			}
		})
	}
	// Replacement happens before the cut: each "\xffa" becomes four bytes, so 22 of them are cut to 16.
	got := label(&config.Project{}, []string{strings.Repeat("\xffa", 22)})
	if want := strings.Repeat("\uFFFDa", 16); got != want {
		t.Errorf("replace-then-cut = %q, want %q", got, want)
	}
	// A local rule is not consulted.
	local := &config.Project{Local: [][]string{{"make", "format"}}}
	if got := label(local, []string{"make", "format"}); got != "make" {
		t.Errorf("local rule label = %q", got)
	}
}

func TestLastCommit(t *testing.T) {
	state := t.TempDir()
	store := runlog.Open(state, nil)
	sha := "0123456789abcdef0123456789abcdef01234567"
	m := runlog.Meta{ID: "r1", Host: "h", Argv: []string{"make"}, Cwd: "/w", Commit: sha, Overlays: []string{"a.txt", "dir"}}
	var b bytes.Buffer
	writeLast(&b, store, m, func(string) (string, bool) { return "other", true })
	out := b.String()
	if !strings.Contains(out, "command:  make\ncommit:   "+sha+"\noverlays: a.txt, dir\ncwd:      /w\n") {
		t.Errorf("output:\n%s", out)
	}
	if strings.Contains(out, treeChangedNote) {
		t.Errorf("a commit run reports a tree change:\n%s", out)
	}
	b.Reset()
	writeLast(&b, store, runlog.Meta{ID: "r2", Argv: []string{"make"}}, func(string) (string, bool) { return "", false })
	if strings.Contains(b.String(), "commit:") || strings.Contains(b.String(), "overlays:") {
		t.Errorf("plain run shows commit lines:\n%s", b.String())
	}
}

func TestPsArgs(t *testing.T) {
	for _, args := range [][]string{nil, {"--all"}} {
		if err := checkPsArgs(args); err != nil {
			t.Errorf("%q: %v", args, err)
		}
	}
	for _, args := range [][]string{{"--all", "--all"}, {"-a"}, {"x"}, {"--all", "x"}, {""}} {
		err := checkPsArgs(args)
		if err == nil || err.Error() != "usage error: ps takes only --all" {
			t.Errorf("%q: err = %v", args, err)
		}
	}
}

func TestPsHosts(t *testing.T) {
	tmp := t.TempDir()
	open := func(name string) *os.File {
		f, err := os.Create(filepath.Join(tmp, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	slurp := func(name string) string {
		b, err := os.ReadFile(filepath.Join(tmp, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	user := &config.User{Host: "alpha", Routes: []config.Route{{Host: "beta"}, {Host: "gamma"}}}
	query := func(host string, stderr *os.File) (*proto.PsReport, run.Outcome) {
		if host == "beta" {
			_, _ = fmt.Fprintf(stderr, "[sendaway] beta: connection refused\n")
			return nil, run.Outcome{Code: run.ExitFailure}
		}
		// The first host answers last, yet is printed first.
		if host == "alpha" {
			time.Sleep(50 * time.Millisecond)
		}
		return &proto.PsReport{NowUnixMs: 1, CPUs: 8, Load: "1.00"}, run.Outcome{}
	}

	stdout, stderr := open("out"), open("err")
	if code := psCmd(nil, stdout, stderr, user, "/cfg.yml", query); code != run.ExitFailure {
		t.Errorf("code = %d, want %d", code, run.ExitFailure)
	}
	if got, want := slurp("out"), "alpha: 8 CPUs, load 1.00\nno runs\n\ngamma: 8 CPUs, load 1.00\nno runs\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if got := slurp("err"); got != "[sendaway] beta: connection refused\n" {
		t.Errorf("stderr = %q", got)
	}

	ok := func(_ string, _ *os.File) (*proto.PsReport, run.Outcome) {
		return &proto.PsReport{CPUs: 2}, run.Outcome{}
	}
	if code := psCmd(nil, open("out2"), open("err2"), user, "/cfg.yml", ok); code != 0 {
		t.Errorf("all hosts answering: code = %d", code)
	}

	if code := psCmd(nil, open("out3"), open("err3"), &config.User{}, "/cfg.yml", ok); code != run.ExitFailure {
		t.Errorf("no host: code = %d", code)
	}
	if got := slurp("err3"); got != "[sendaway] no host configured in /cfg.yml\n" {
		t.Errorf("no host stderr = %q", got)
	}
	if code := psCmd([]string{"x"}, open("out4"), open("err4"), user, "/cfg.yml", ok); code != run.ExitFailure {
		t.Errorf("bad args: code = %d", code)
	}
	if got := slurp("err4"); got != "[sendaway] usage error: ps takes only --all\n" {
		t.Errorf("bad args stderr = %q", got)
	}
}

func TestRunsCommitSuffix(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	ms := []runlog.Meta{
		{ID: "r2", Host: "h", Argv: []string{"make", "test"}, Root: "/w", Commit: sha},
		{ID: "r1", Host: "h", Argv: []string{"make"}, Root: "/w"},
	}
	var b bytes.Buffer
	writeRuns(&b, ms, func(string) (string, bool) { return "x", true })
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], "make test  (commit 0123456789ab)") {
		t.Errorf("commit run line: %q", lines)
	}
	if strings.Contains(lines[0], treeChangedNote) || strings.Contains(lines[1], "(commit") {
		t.Errorf("lines: %q", lines)
	}
}
