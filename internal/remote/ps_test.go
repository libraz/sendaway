package remote

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/libraz/sendaway/internal/lock"
	"github.com/libraz/sendaway/internal/proto"
)

// holdLock takes the lock of state directory dir with the given holder record
// until the test ends.
func holdLock(t *testing.T, dir, holder string) {
	t.Helper()
	l, err := lock.Acquire(context.Background(), filepath.Join(dir, lockFile), []byte(holder), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Release() })
}

func writeStatus(t *testing.T, dir, run, content string) {
	t.Helper()
	sd := filepath.Join(dir, statusDir)
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, run), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPsOp(t *testing.T) {
	t.Run("report", func(t *testing.T) {
		e := newSpaceEnv(t)
		now := time.Now().Truncate(time.Second)
		ms := func(ago time.Duration) int64 { return now.Add(-ago).UnixMilli() }

		idleNew, idleOld, gone := e.path("idle-new"), e.path("idle-old"), e.path("gone")
		busy, fetching, broken := e.path("busy"), e.path("fetching"), e.path("broken")
		e.addCopy(idleNew, idleNew, now.Add(-time.Hour))
		e.addCopy(idleOld, idleOld, now.Add(-3*time.Hour))
		e.addCopy(gone, gone, now.Add(-2*time.Hour))
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}
		busyDir := e.addCopy(busy, busy, now.Add(-5*time.Minute))
		holdLock(t, busyDir, `{"run":"r-busy","started_unix_ms":`+strconv.FormatInt(ms(10*time.Minute), 10)+`,"pid":1,"label":"make test*"}`)
		writeStatus(t, busyDir, "r-busy", "stage 4/12: ctest\nnext line\n")
		writeStatus(t, busyDir, "r-old", "stale\n")
		holdLock(t, e.addCopy(fetching, fetching, now.Add(-4*time.Hour)),
			`{"run":"","started_unix_ms":`+strconv.FormatInt(ms(20*time.Minute), 10)+`,"pid":1,"label":"fetch"}`)
		holdLock(t, e.addCopy(broken, broken, now.Add(-6*time.Hour)), `{"run":`)

		load := filepath.Join(t.TempDir(), "loadavg")
		if err := os.WriteFile(load, []byte("18.20 17.95 16.00 3/412 9876\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		e.srv.loadavgFile = load

		before := time.Now().UnixMilli()
		rep, err := e.srv.psReport()
		after := time.Now().UnixMilli()
		if err != nil {
			t.Fatal(err)
		}
		if rep.CPUs != runtime.NumCPU() || rep.Load != "18.20" || rep.NowUnixMs < before || rep.NowUnixMs > after {
			t.Errorf("cpus %d, load %q, now %d; want %d, \"18.20\", within [%d, %d]",
				rep.CPUs, rep.Load, rep.NowUnixMs, runtime.NumCPU(), before, after)
		}
		want := []proto.PsCopy{
			{Root: broken, UsedUnixMs: ms(6 * time.Hour), Held: true},
			{Root: fetching, UsedUnixMs: ms(4 * time.Hour), Held: true, StartedUnixMs: ms(20 * time.Minute), Label: "fetch"},
			{Root: busy, UsedUnixMs: ms(5 * time.Minute), Held: true, Run: "r-busy", StartedUnixMs: ms(10 * time.Minute),
				Label: "make test*", Status: "stage 4/12: ctest"},
			{Root: idleNew, UsedUnixMs: ms(time.Hour)},
			{Root: gone, UsedUnixMs: ms(2 * time.Hour), Missing: true},
			{Root: idleOld, UsedUnixMs: ms(3 * time.Hour)},
		}
		if !slices.Equal(rep.Copies, want) {
			t.Fatalf("copies:\n%+v\nwant:\n%+v", rep.Copies, want)
		}
	})

	t.Run("load", func(t *testing.T) {
		dir := t.TempDir()
		cases := []struct{ content, want string }{
			{"0.50 0.40 0.30 1/100 42\n", "0.50"},
			{"busy 1 2\n", ""},
			{"", ""},
		}
		for _, tc := range cases {
			name := filepath.Join(dir, "loadavg")
			if err := os.WriteFile(name, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := readLoad(name); got != tc.want {
				t.Errorf("readLoad(%q) = %q, want %q", tc.content, got, tc.want)
			}
		}
		if got := readLoad(filepath.Join(dir, "missing")); got != "" {
			t.Errorf("readLoad(missing) = %q, want empty", got)
		}
	})

	t.Run("op", func(t *testing.T) {
		f := newFixture(t)
		if e, _ := f.runExec(t, f.request("true"), nil); e.Error != "" || e.Code != 0 {
			t.Fatalf("exec: %+v", e)
		}
		used, err := os.Stat(filepath.Join(f.repoDir(t), rootFile))
		if err != nil {
			t.Fatal(err)
		}
		c := f.start(t)
		c.startPings()
		// No root and no send time: ps skips the root and clock checks.
		c.send(proto.Request{Protocol: proto.Protocol, Op: proto.OpPs})
		e, got := c.exit()
		if e.Error != "" {
			t.Fatalf("ps: %+v", e)
		}
		var infos [][]byte
		for _, fr := range got {
			if fr.typ == proto.TypeInfo {
				infos = append(infos, fr.body)
			}
		}
		if len(infos) != 1 {
			t.Fatalf("%d info frames, want 1", len(infos))
		}
		var rep proto.PsReport
		if err := json.Unmarshal(infos[0], &rep); err != nil {
			t.Fatal(err)
		}
		want := []proto.PsCopy{{Root: f.root, UsedUnixMs: used.ModTime().UnixMilli()}}
		if !slices.Equal(rep.Copies, want) || rep.CPUs != runtime.NumCPU() {
			t.Fatalf("report %+v, want copies %+v", rep, want)
		}
	})
}

func TestStatusFile(t *testing.T) {
	t.Run("run", func(t *testing.T) {
		f := newFixture(t)
		dir := f.repoDir(t)
		writeStatus(t, dir, "r-old", "stale\n")
		f.write(t, "w", "1")
		req := f.request("sh", "-c", `printf '%s\n' "$SENDAWAY_STATUS"; ls -A "$(dirname "$SENDAWAY_STATUS")"; printf 'cmd\n' > "$SENDAWAY_STATUS"`)
		req.Manifest = []string{"w"}
		req.Prepare = []proto.PrepareRule{{
			When: []string{"w"},
			Run:  []string{"sh", "-c", `printf 'prep %s\n' "$SENDAWAY_STATUS"; printf 'from prepare\n' > "$SENDAWAY_STATUS"`},
		}}
		e, got := f.runExec(t, req, nil)
		if e.Error != "" || e.Code != 0 {
			t.Fatalf("exit = %+v", e)
		}
		want := filepath.Join(dir, statusDir, "r-test")
		if n := notes(got); !slices.Contains(n, "prep "+want) {
			t.Errorf("prepare notes %q lack the status path %s", n, want)
		}
		// The leftover of an earlier run and prepare's line are gone before the command.
		if out := text(got, proto.TypeOut); out != want+"\n" {
			t.Errorf("command output %q, want only %q", out, want+"\n")
		}
		assertStatusEmpty(t, dir)
	})

	t.Run("replaced", func(t *testing.T) {
		f := newFixture(t)
		dir := f.repoDir(t)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		keep := filepath.Join(outside, "keep")
		if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		sd := filepath.Join(dir, statusDir)
		if err := os.Symlink(outside, sd); err != nil {
			t.Fatal(err)
		}
		if e, _ := f.runExec(t, f.request("true"), nil); e.Error != "" || e.Code != 0 {
			t.Fatalf("symlink: exit = %+v", e)
		}
		if _, err := os.Lstat(keep); err != nil {
			t.Fatalf("clearing followed the symlink: %v", err)
		}
		assertStatusEmpty(t, dir)

		if err := os.Remove(sd); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sd, []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		if e, _ := f.runExec(t, f.request("true"), nil); e.Error != "" || e.Code != 0 {
			t.Fatalf("file: exit = %+v", e)
		}
		assertStatusEmpty(t, dir)
	})

	t.Run("unclearable", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("permissions do not stop root")
		}
		f := newFixture(t)
		dir := f.repoDir(t)
		stuck := filepath.Join(dir, statusDir, "stuck")
		if err := os.MkdirAll(stuck, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stuck, "f"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(stuck, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(stuck, 0o700) })
		e, got := f.runExec(t, f.request("sh", "-c", `printf '%s\n' "$SENDAWAY_STATUS"`), nil)
		if e.Error != "" || e.Code != 0 {
			t.Fatalf("exit = %+v", e)
		}
		if !slices.ContainsFunc(notes(got), func(n string) bool { return strings.HasPrefix(n, "cannot clear status directory: ") }) {
			t.Errorf("notes %q lack the clearing failure", notes(got))
		}
		if out, want := text(got, proto.TypeOut), filepath.Join(dir, statusDir, "r-test")+"\n"; out != want {
			t.Errorf("command output %q, want %q", out, want)
		}
	})

	t.Run("read", func(t *testing.T) {
		long := strings.Repeat("é", statusMaxRunes)
		cases := []struct {
			name, content, want string
		}{
			{"line", "stage 3/12: unit tests\n", "stage 3/12: unit tests"},
			{"empty", "", ""},
			{"no newline", "building", "building"},
			{"first line only", "first\nsecond\n", "first"},
			{"crlf", "crlf\r\n", "crlf"},
			{"controls", "a\x1bb\tc\x7fd\u0085e\u202ef\n", "a b c d e f"},
			{"invalid utf-8", "\xffok\n", "\uFFFDok"},
			{"padding", "  pad  \n", "pad"},
			{"past 4 KiB", strings.Repeat(" ", statusReadMax) + "late\n", ""},
			{"80 runes", long + "\n", long},
			{"81 runes", long + "x\n", long + "…"},
		}
		for _, tc := range cases {
			dir := t.TempDir()
			writeStatus(t, dir, "r-1", tc.content)
			if got := readStatus(dir, "r-1"); got != tc.want {
				t.Errorf("%s: readStatus = %q, want %q", tc.name, got, tc.want)
			}
		}

		dir := t.TempDir()
		writeStatus(t, dir, "r-old", "stale\n")
		writeStatus(t, dir, "target", "linked\n")
		sd := filepath.Join(dir, statusDir)
		if err := syscall.Mkfifo(filepath.Join(sd, "r-fifo"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("target", filepath.Join(sd, "r-link")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(sd, "r-dir"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, run := range []string{"r-new", "r-fifo", "r-link", "r-dir", "", ".", "..", "../" + statusDir + "/r-old"} {
			if got := readStatus(dir, run); got != "" {
				t.Errorf("readStatus(%q) = %q, want empty", run, got)
			}
		}
	})
}

func assertStatusEmpty(t *testing.T, dir string) {
	t.Helper()
	sd := filepath.Join(dir, statusDir)
	info, err := os.Lstat(sd)
	if err != nil || !info.IsDir() {
		t.Fatalf("status directory %v, %v; want a real directory", info, err)
	}
	if entries, err := os.ReadDir(sd); err != nil || len(entries) != 0 {
		t.Fatalf("status directory holds %v, %v; want nothing", entries, err)
	}
}
