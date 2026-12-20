package remote

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/libraz/sendaway/internal/proto"
)

func mtimeTestGet(t *testing.T, f *fixture, rel string) time.Time {
	t.Helper()
	info, err := os.Lstat(filepath.Join(f.root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime()
}

func mtimeTestSet(t *testing.T, f *fixture, rel string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(f.root, rel), at, at); err != nil {
		t.Fatal(err)
	}
}

func mtimeTestNoErrorNote(t *testing.T, got []frame) {
	t.Helper()
	for _, n := range notes(got) {
		if strings.HasPrefix(n, "cannot adjust mtimes: ") || n == mtimePendingNote {
			t.Fatalf("unexpected note %q", n)
		}
	}
}

// TestMtimeBump shares one copy across subtests that depend on each other's
// state, so they only run in order. first-sync uses a copy of its own, which
// has no stored manifest.
func TestMtimeBump(t *testing.T) {
	f := newFixture(t)
	t0 := time.Now().Add(-time.Hour).Truncate(time.Second)
	f.write(t, "src.c", "v1")
	f.write(t, "other.c", "o1")
	f.write(t, "build/obj.o", "obj")
	mtimeTestSet(t, f, "src.c", t0)
	mtimeTestSet(t, f, "other.c", t0)
	mtimeTestSet(t, f, "build/obj.o", t0.Add(10*time.Minute))
	manifest := []string{"other.c", "src.c"}
	var rec mtimeRecord

	t.Run("replaced", func(t *testing.T) {
		req := f.request("true")
		req.Manifest = manifest
		var pushEnd time.Time
		e, got := f.runExec(t, req, func() {
			f.write(t, "src.c", "v2")
			mtimeTestSet(t, f, "src.c", t0.Add(time.Second))
			pushEnd = time.Now()
		})
		if e.Error != "" || e.Code != 0 {
			t.Fatalf("exit = %+v", e)
		}
		mtimeTestNoErrorNote(t, got)
		src := mtimeTestGet(t, f, "src.c")
		if src.Before(pushEnd) || !src.After(mtimeTestGet(t, f, "build/obj.o")) {
			t.Fatalf("src.c mtime %v, want at least %v", src, pushEnd)
		}
		st := readMtimeState(f.repoDir(t))
		rec = st.Files["src.c"]
		want := mtimeRecord{Size: 2, Local: t0.Add(time.Second).UnixNano(), Bumped: src.UnixNano()}
		if st.Pending || len(st.Files) != 1 || rec != want {
			t.Fatalf("state = %+v, want only src.c %+v", st, want)
		}
	})

	t.Run("unchanged-next-push", func(t *testing.T) {
		req := f.request("true")
		req.Manifest = manifest
		e, got := f.runExec(t, req, func() {
			if mt := mtimeTestGet(t, f, "src.c").UnixNano(); mt != rec.Local {
				t.Errorf("during push src.c mtime %d, want local %d", mt, rec.Local)
			}
			if !readMtimeState(f.repoDir(t)).Pending {
				t.Error("state not pending during push")
			}
		})
		if e.Error != "" || e.Code != 0 {
			t.Fatalf("exit = %+v", e)
		}
		if n := notes(got); len(n) != 0 {
			t.Fatalf("unexpected notes %q", n)
		}
		if mt := mtimeTestGet(t, f, "src.c").UnixNano(); mt != rec.Bumped {
			t.Fatalf("src.c mtime %d, want bumped %d", mt, rec.Bumped)
		}
		if st := readMtimeState(f.repoDir(t)); st.Pending || st.Files["src.c"] != rec {
			t.Fatalf("state = %+v", st)
		}
	})

	t.Run("aborted-push", func(t *testing.T) {
		req := f.request("true")
		req.Manifest = manifest
		c := f.start(t)
		c.startPings()
		c.send(req)
		c.until(proto.TypeReady)
		f.write(t, "other.c", "o2")
		mtimeTestSet(t, f, "other.c", t0.Add(2*time.Second))
		pushEnd := time.Now()
		if err := c.frame(proto.TypeCancel); err != nil {
			t.Fatal(err)
		}
		e, _ := c.exit()
		assertCancelled(t, e)
		other := mtimeTestGet(t, f, "other.c")
		if other.Before(pushEnd) {
			t.Fatalf("other.c mtime %v, want at least %v", other, pushEnd)
		}
		if mt := mtimeTestGet(t, f, "src.c").UnixNano(); mt != rec.Bumped {
			t.Fatalf("src.c mtime %d, want bumped %d", mt, rec.Bumped)
		}
		st := readMtimeState(f.repoDir(t))
		want := mtimeRecord{Size: 2, Local: t0.Add(2 * time.Second).UnixNano(), Bumped: other.UnixNano()}
		if st.Pending || st.Files["other.c"] != want || st.Files["src.c"] != rec {
			t.Fatalf("state = %+v, want other.c %+v", st, want)
		}
	})

	t.Run("changed-on-host", func(t *testing.T) {
		req := f.request("sh", "-c", "printf v9 > src.c")
		req.Manifest = manifest
		if e, _ := f.runExec(t, req, nil); e.Error != "" || e.Code != 0 {
			t.Fatalf("exit = %+v", e)
		}
		host := mtimeTestGet(t, f, "src.c")
		if host.UnixNano() == rec.Bumped || host.UnixNano() == rec.Local {
			t.Fatalf("command did not move src.c mtime: %v", host)
		}

		req = f.request("true")
		req.Manifest = manifest
		e, got := f.runExec(t, req, func() {
			if mt := mtimeTestGet(t, f, "src.c"); !mt.Equal(host) {
				t.Errorf("src.c mtime %v during push, want the host's %v", mt, host)
			}
			if _, ok := readMtimeState(f.repoDir(t)).Files["src.c"]; ok {
				t.Error("record of a file changed on the host kept")
			}
		})
		if e.Error != "" || e.Code != 0 {
			t.Fatalf("exit = %+v", e)
		}
		mtimeTestNoErrorNote(t, got)
		if mt := mtimeTestGet(t, f, "src.c"); !mt.Equal(host) {
			t.Fatalf("src.c mtime %v, want the host's %v", mt, host)
		}
		if _, ok := readMtimeState(f.repoDir(t)).Files["src.c"]; ok {
			t.Fatal("src.c recorded again")
		}
	})

	// pushNew runs with new.c added to the manifest, arriving with mtime t0,
	// and checks it was raised past the push and the build output and recorded.
	pushNew := func(t *testing.T) {
		t.Helper()
		req := f.request("true")
		req.Manifest = slices.Concat(manifest, []string{"new.c"})
		var pushEnd time.Time
		e, got := f.runExec(t, req, func() {
			if f.exists("new.c") {
				t.Error("new.c exists before the push")
			}
			f.write(t, "new.c", "n")
			mtimeTestSet(t, f, "new.c", t0)
			pushEnd = time.Now()
		})
		if e.Error != "" || e.Code != 0 {
			t.Fatalf("exit = %+v", e)
		}
		mtimeTestNoErrorNote(t, got)
		mt := mtimeTestGet(t, f, "new.c")
		if mt.Before(pushEnd) || !mt.After(mtimeTestGet(t, f, "build/obj.o")) {
			t.Fatalf("new.c mtime %v, want at least %v", mt, pushEnd)
		}
		want := mtimeRecord{Size: 1, Local: t0.UnixNano(), Bumped: mt.UnixNano()}
		if r := readMtimeState(f.repoDir(t)).Files["new.c"]; r != want {
			t.Fatalf("new.c record %+v, want %+v", r, want)
		}
	}

	t.Run("new-path", pushNew)

	t.Run("reappearing", func(t *testing.T) {
		req := f.request("true")
		req.Manifest = manifest
		e, _ := f.runExec(t, req, func() {
			if f.exists("new.c") {
				t.Error("new.c not deleted when it left the manifest")
			}
		})
		if e.Error != "" || e.Code != 0 {
			t.Fatalf("exit = %+v", e)
		}
		pushNew(t)
	})

	t.Run("first-sync", func(t *testing.T) {
		g := newFixture(t)
		req := g.request("true")
		req.Manifest = []string{"a.c"}
		e, got := g.runExec(t, req, func() {
			g.write(t, "a.c", "a")
			mtimeTestSet(t, g, "a.c", t0)
		})
		if e.Error != "" || e.Code != 0 {
			t.Fatalf("exit = %+v", e)
		}
		mtimeTestNoErrorNote(t, got)
		if mt := mtimeTestGet(t, g, "a.c"); !mt.Equal(t0) {
			t.Fatalf("a.c mtime %v, want %v", mt, t0)
		}
		if _, ok := readMtimeState(g.repoDir(t)).Files["a.c"]; ok {
			t.Fatal("path of a first sync recorded")
		}
	})
}

func TestMtimeStateCorrupt(t *testing.T) {
	f := newFixture(t)
	old := time.Now().Add(-time.Hour)
	f.write(t, "a", "a1")
	mtimeTestSet(t, f, "a", old)
	dir := f.repoDir(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, mtimeFile)
	if err := os.WriteFile(state, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	req := f.request("true")
	req.Manifest = []string{"a"}
	e, got := f.runExec(t, req, func() {
		f.write(t, "a", "a2")
		mtimeTestSet(t, f, "a", old.Add(time.Second))
	})
	if e.Error != "" || e.Code != 0 {
		t.Fatalf("corrupt: exit = %+v", e)
	}
	mtimeTestNoErrorNote(t, got)
	st := readMtimeState(dir)
	if r, ok := st.Files["a"]; st.Pending || !ok || r.Local != old.Add(time.Second).UnixNano() {
		t.Fatalf("state after a corrupt file = %+v", st)
	}

	if err := os.WriteFile(state, []byte(`{"pending":true,"files":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e, got = f.runExec(t, req, nil)
	if e.Error != "" || e.Code != 0 {
		t.Fatalf("pending: exit = %+v", e)
	}
	if n := notes(got); !slices.Equal(n, []string{mtimePendingNote}) {
		t.Fatalf("notes = %q, want only the pending note", n)
	}
	if st := readMtimeState(dir); st.Pending {
		t.Fatalf("pending mark left: %+v", st)
	}
}
