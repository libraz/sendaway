package runlog

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"
)

// recorder returns a helper that creates and records a run at the store's clock.
func recorder(t *testing.T, s *Store) func(host string) *Run {
	t.Helper()
	return func(host string) *Run {
		t.Helper()
		r, err := s.Create()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Log.WriteString("hello\n"); err != nil {
			t.Fatal(err)
		}
		for _, d := range []string{r.Dir(), r.ArtifactsDir(), s.FetchedDir(r.ID)} {
			fi, err := os.Stat(d)
			if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
				t.Fatalf("bad dir %s: %v %v", d, fi, err)
			}
		}
		if err := r.Record(Meta{Argv: []string{"make"}, Host: host, Fingerprint: "fp"}); err != nil {
			t.Fatal(err)
		}
		return r
	}
}

func TestRecordDoesNotPrune(t *testing.T) {
	clock := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	s := Open(t.TempDir(), func() time.Time { return clock })
	record := recorder(t, s)

	first := record("a")
	if got, _ := os.ReadFile(filepath.Join(s.Dir(first.ID), logName)); string(got) != "hello\n" {
		t.Fatalf("output.log = %q", got)
	}
	latest, err := s.Latest()
	if err != nil || latest.ID != first.ID || latest.Host != "a" {
		t.Fatalf("latest = %+v, %v", latest, err)
	}

	for range MaxRuns {
		clock = clock.Add(time.Second)
		record("b")
	}
	ms, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != MaxRuns+1 {
		t.Fatalf("kept %d runs before Prune, want %d", len(ms), MaxRuns+1)
	}
	for i := 1; i < len(ms); i++ {
		if ms[i-1].ID <= ms[i].ID {
			t.Fatal("not newest first")
		}
	}

	if err := s.Prune(); err != nil {
		t.Fatal(err)
	}
	ms, _ = s.List()
	if len(ms) != MaxRuns {
		t.Fatalf("kept %d runs after Prune, want %d", len(ms), MaxRuns)
	}
	if _, err := os.Stat(s.Dir(first.ID)); !os.IsNotExist(err) {
		t.Fatalf("oldest run not pruned: %v", err)
	}
}

func TestPruneKeepsInProgress(t *testing.T) {
	clock := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	s := Open(t.TempDir(), func() time.Time { return clock })
	record := recorder(t, s)

	running, err := s.Create()
	if err != nil {
		t.Fatal(err)
	}
	for range MaxRuns + 5 {
		clock = clock.Add(time.Second)
		record("b")
		if err := s.Prune(); err != nil {
			t.Fatal(err)
		}
	}
	ms, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != MaxRuns {
		t.Fatalf("kept %d recorded runs, want %d", len(ms), MaxRuns)
	}
	if _, err := os.Stat(running.Dir()); err != nil {
		t.Fatalf("in-progress run removed: %v", err)
	}

	// Past MaxAge the run without meta.json goes too.
	clock = clock.Add(MaxAge + time.Hour)
	if err := s.Prune(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(running.Dir()); !os.IsNotExist(err) {
		t.Fatalf("stale in-progress run not pruned: %v", err)
	}
	if ms, _ = s.List(); len(ms) != 0 {
		t.Fatalf("after age prune: %d runs", len(ms))
	}
}

func TestGet(t *testing.T) {
	clock := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	// Each Create gets its own second, so the two ids never collide.
	s := Open(t.TempDir(), func() time.Time { clock = clock.Add(time.Second); return clock })
	r, err := s.Create()
	if err != nil {
		t.Fatal(err)
	}
	pending := r.ID
	done, err := s.Create()
	if err != nil {
		t.Fatal(err)
	}
	if err := done.Record(Meta{Host: "h"}); err != nil {
		t.Fatal(err)
	}

	m, err := s.Get(done.ID)
	if err != nil || m.ID != done.ID || m.Host != "h" {
		t.Fatalf("Get = %+v, %v", m, err)
	}
	for _, c := range []struct{ id, want string }{
		{"../x", `invalid run id "../x"`},
		{"", `invalid run id ""`},
		{"r-20261001-120000-00é0", `invalid run id "r-20261001-120000-00é0"`},
		{"--help", `invalid run id "--help"`},
		{"r-20261001-120000-0000", `run "r-20261001-120000-0000" not found`},
		{pending, `run "` + pending + `" has no record yet (still running or abandoned)`},
	} {
		if _, err := s.Get(c.id); err == nil || err.Error() != c.want {
			t.Errorf("Get(%q) error = %v, want %q", c.id, err, c.want)
		}
	}
}

func TestTreeChanged(t *testing.T) {
	s := Open(t.TempDir(), nil)
	if _, err := s.Latest(); !errors.Is(err, ErrNoRuns) {
		t.Fatalf("Latest on empty = %v", err)
	}
	r, err := s.Create()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Record(Meta{Fingerprint: "abc"}); err != nil {
		t.Fatal(err)
	}
	m, err := s.Latest()
	if err != nil {
		t.Fatal(err)
	}
	if m.TreeChanged("abc") {
		t.Error("same fingerprint reported as changed")
	}
	if !m.TreeChanged("abd") {
		t.Error("different fingerprint not reported as changed")
	}
}

func TestMetaCommit(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	overlays := []string{"a/b.go", "c"}
	full := Meta{Commit: sha, Overlays: overlays, Fingerprint: "fp"}
	data, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var back Meta
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.Commit != sha || !reflect.DeepEqual(back.Overlays, overlays) {
		t.Fatalf("round trip = %+v", back)
	}

	empty, err := json.Marshal(Meta{Fingerprint: "fp"})
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(empty, &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"commit", "overlays"} {
		if _, ok := keys[k]; ok {
			t.Errorf("empty Meta encodes key %q", k)
		}
	}

	// A commit run's tree is the commit, so a fingerprint mismatch is not a change.
	if full.TreeChanged("other") {
		t.Error("commit run reported tree as changed")
	}
}

func TestLatestWithinOneSecond(t *testing.T) {
	state := t.TempDir()
	s := Open(state, nil)
	// Same second, so the id order is decided by the random suffix alone.
	for _, r := range []struct {
		id    string
		start int64
	}{{"r-20261001-120000-ffff", 1000}, {"r-20261001-120000-0000", 1500}} {
		dir := filepath.Join(state, "runs", r.id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		meta := []byte(`{"id":"` + r.id + `","start_unix_ms":` + strconv.FormatInt(r.start, 10) + `}`)
		if err := os.WriteFile(filepath.Join(dir, metaName), meta, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m, err := s.Latest()
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "r-20261001-120000-0000" {
		t.Fatalf("latest = %s, want the run that started last", m.ID)
	}
}
