//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// psRows returns the whitespace-split lines of a ps output.
func psRows(out string) [][]string {
	var rows [][]string
	for l := range strings.SplitSeq(out, "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			rows = append(rows, f)
		}
	}
	return rows
}

// runningRow returns the row of the running run in root, or nil.
func runningRow(out, root string) []string {
	for _, f := range psRows(out) {
		if len(f) >= 4 && strings.HasPrefix(f[0], "r-") && f[3] == root {
			return f
		}
	}
	return nil
}

// TestS15Ps checks that ps shows a running run with its label and status,
// that a shared lock held by another process does not make a copy look in
// use, and that the copy is listed as idle afterwards.
func TestS15Ps(t *testing.T) {
	e := newEnv(t)
	e.writeFile("slow.sh", `#!/bin/sh
echo "stage 2/5: linking" > "$SENDAWAY_STATUS"
i=0
while [ ! -e "$1" ] && [ "$i" -lt 600 ]; do sleep 0.1; i=$((i + 1)); done
`)
	if err := os.Chmod(e.path("slow.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(filepath.Dir(e.root), "release")

	p := e.start("run", "./slow.sh", release)
	var row []string
	deadline := time.Now().Add(30 * time.Second)
	for len(row) < 5 {
		if time.Now().After(deadline) {
			t.Fatal("no ps row with a status within 30s")
		}
		time.Sleep(500 * time.Millisecond)
		r := e.sendaway("ps")
		mustSucceed(t, "ps", r)
		row = runningRow(r.stdout, e.root)
	}
	if row[2] != "slow.sh" || strings.Join(row[4:], " ") != "stage 2/5: linking" {
		t.Errorf("ps row: want label slow.sh and status %q, got %q", "stage 2/5: linking", row)
	}

	if _, err := e.remoteSh(`touch "$1"`, release); err != nil {
		t.Fatal(err)
	}
	res := p.wait(cmdTimeout)
	mustSucceed(t, "run", res)
	if id := res.runID(t); row[0] != id {
		t.Errorf("ps run id %s, trailer run id %s", row[0], id)
	}
	if after := e.sendaway("ps"); runningRow(after.stdout, e.root) != nil {
		t.Errorf("ps still lists the finished run:\n%s", after)
	}

	// A shared lock held by another process must not read as a run.
	held := make(chan error, 1)
	marker := filepath.Join(filepath.Dir(e.root), "held")
	go func() {
		_, err := e.remoteSh(`flock -s "$1" sh -c 'touch "$1"; sleep 5' sh "$2"`, e.remoteStateDir()+"/lock", marker)
		held <- err
	}()
	for deadline = time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if _, err := e.remoteSh(`test -e "$1"`, marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("flock holder did not start")
		}
	}
	probe := e.sendaway("ps")
	mustSucceed(t, "ps under a shared lock", probe)
	if runningRow(probe.stdout, e.root) != nil {
		t.Errorf("a shared lock made the idle copy look in use:\n%s", probe)
	}
	if err := <-held; err != nil {
		t.Errorf("flock holder: %v", err)
	}

	all := e.sendaway("ps", "--all")
	mustSucceed(t, "ps --all", all)
	idle := false
	for _, f := range psRows(all.stdout[max(strings.Index(all.stdout, "idle copies:"), 0):]) {
		if len(f) > 0 && f[len(f)-1] == e.root {
			idle = true
		}
	}
	if !strings.Contains(all.stdout, "idle copies:") || !idle {
		t.Errorf("ps --all must list %s as idle:\n%s", e.root, all)
	}
}
