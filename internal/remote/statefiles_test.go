package remote

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/libraz/sendaway/internal/proto"
)

var backquoted = regexp.MustCompile("`([^`]+)`")

// documentedStateNames returns the names the `repos/<hash>/` row of the table
// in doc lists, without the row's own path.
func documentedStateNames(t *testing.T, doc string) []string {
	t.Helper()
	b, err := os.ReadFile(doc)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 3 || !strings.HasPrefix(strings.TrimSpace(cells[1]), "`repos/<hash>/`") {
			continue
		}
		var names []string
		for _, m := range backquoted.FindAllStringSubmatch(cells[1], -1)[1:] {
			names = append(names, strings.TrimSuffix(m[1], "/"))
		}
		slices.Sort(names)
		return names
	}
	t.Fatalf("%s has no table row for repos/<hash>/", doc)
	return nil
}

// TestHostStateFiles checks that the names the build-host page lists for a
// repository state directory are the names a run leaves there.
func TestHostStateFiles(t *testing.T) {
	f := newFixture(t)
	f.write(t, "wait.sh", "#!/bin/sh\nprintf '%s\\n' working > \"$SENDAWAY_STATUS\"\nwhile [ ! -e \"$1\" ]; do sleep 0.05; done\n")
	if err := os.Chmod(filepath.Join(f.root, "wait.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write(t, "src.c", "v1")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	mtimeTestSet(t, f, "src.c", old)

	release := filepath.Join(t.TempDir(), "release")
	req := f.request("./wait.sh", release)
	req.Manifest = []string{"src.c", "wait.sh"}
	req.Prepare = []proto.PrepareRule{{When: []string{"src.c"}, Run: []string{"true"}}}

	// The pushed file is replaced and keeps an old local time, so the host
	// raises it and records the change.
	c := f.start(t)
	c.startPings()
	c.send(req)
	c.until(proto.TypeReady)
	f.write(t, "src.c", "v2")
	mtimeTestSet(t, f, "src.c", old.Add(time.Second))
	if err := c.frame(proto.TypePushed); err != nil {
		t.Fatal(err)
	}

	dir := f.repoDir(t)
	status := filepath.Join(dir, statusDir, req.Run)
	deadline := time.Now().Add(waitLimit)
	for !exists(status) {
		if time.Now().After(deadline) {
			t.Fatal("the command never wrote its status")
		}
		time.Sleep(20 * time.Millisecond)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(got)

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if e, _ := c.exit(); e.Error != "" || e.Code != 0 {
		t.Fatalf("exit = %+v", e)
	}

	t.Run("en", func(t *testing.T) {
		want := documentedStateNames(t, filepath.Join("..", "..", "docs", "en", "build-host.md"))
		if !slices.Equal(got, want) {
			t.Errorf("state directory holds %q, docs/en/build-host.md lists %q", got, want)
		}
	})
	t.Run("ja", func(t *testing.T) {
		want := documentedStateNames(t, filepath.Join("..", "..", "docs", "ja", "build-host.md"))
		if !slices.Equal(got, want) {
			t.Errorf("state directory holds %q, docs/ja/build-host.md lists %q", got, want)
		}
	})
}
