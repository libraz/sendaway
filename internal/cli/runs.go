package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/libraz/sendaway/internal/manifest"
	"github.com/libraz/sendaway/internal/runlog"
	"github.com/libraz/sendaway/internal/shim"
)

const treeChangedNote = "(tree changed since this run)"

func runsCmd(out io.Writer, args []string) error {
	if len(args) > 0 {
		return usage("this command takes no arguments")
	}
	state, err := stateDir()
	if err != nil {
		return err
	}
	ms, err := runlog.Open(state, nil).List()
	if err != nil {
		return err
	}
	writeRuns(out, ms, currentFingerprint)
	return nil
}

// lastCmd summarizes the run given by --run, else the latest run of the
// project above the current directory, else the latest run on the machine.
func lastCmd(out io.Writer, args []string) error {
	id, rest, err := splitRunFlag(args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usage("this command takes no arguments")
	}
	state, err := stateDir()
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	store := runlog.Open(state, nil)
	var m runlog.Meta
	switch file, ok := shim.FindConfig(cwd); {
	case ok:
		m, err = selectRun(store, id, filepath.Dir(file), 0, false)
	case id != "":
		m, err = store.Get(id)
	default:
		m, err = store.Latest()
	}
	if err != nil {
		return err
	}
	writeLast(out, store, m, currentFingerprint)
	return nil
}

// runSource is the part of runlog.Store that selectRun reads.
type runSource interface {
	List() ([]runlog.Meta, error)
	Get(id string) (runlog.Meta, error)
}

// splitRunFlag takes a leading "--run <id>" off args.
func splitRunFlag(args []string) (id string, rest []string, err error) {
	if len(args) == 0 || args[0] != "--run" {
		return "", args, nil
	}
	if len(args) < 2 {
		return "", nil, usage("--run needs a run id")
	}
	return args[1], args[2:], nil
}

// selectRun picks the recorded run of the project at root: the run named by
// id, else the newest one. With matchSlot the run must also belong to the
// given slot's copy, the one fetch takes its content from.
func selectRun(runs runSource, id, root string, slot int, matchSlot bool) (runlog.Meta, error) {
	ms, err := runs.List()
	if err != nil {
		return runlog.Meta{}, err
	}
	match := func(m runlog.Meta) bool { return m.Root == root && (!matchSlot || m.Slot == slot) }
	if id != "" {
		m, err := runs.Get(id)
		if err != nil {
			return runlog.Meta{}, err
		}
		if m.Root != root {
			return runlog.Meta{}, fmt.Errorf("run %q belongs to %q, not this project", id, m.Root)
		}
		if matchSlot && m.Slot != slot {
			return runlog.Meta{}, fmt.Errorf("run %q ran in slot %d, not slot %d", id, m.Slot, slot)
		}
		if matchSlot {
			for _, n := range ms {
				if match(n) {
					if n.ID != m.ID {
						return runlog.Meta{}, fmt.Errorf("run %q is not the latest run of this copy; the host copy has changed since", id)
					}
					break
				}
			}
		}
		return m, nil
	}
	for _, m := range ms {
		if match(m) {
			return m, nil
		}
	}
	if matchSlot {
		for _, m := range ms {
			if m.Root != root {
				continue
			}
			hint := fmt.Sprintf("set %s=%d", slotEnv, m.Slot)
			if m.Slot == 0 {
				hint = "unset " + slotEnv
			}
			return runlog.Meta{}, fmt.Errorf("no runs recorded for %s of this project (latest run is in slot %d; %s)", copyName(slot), m.Slot, hint)
		}
		if slot != 0 {
			return runlog.Meta{}, fmt.Errorf("no runs recorded for slot %d of this project", slot)
		}
	}
	return runlog.Meta{}, errors.New("no runs recorded for this project")
}

// copyName names the copy of slot n in messages.
func copyName(n int) string {
	if n == 0 {
		return "the main copy"
	}
	return fmt.Sprintf("slot %d", n)
}

// currentFingerprint computes the fingerprint of the tree at root now; ok is
// false when the tree cannot be read.
func currentFingerprint(root string) (string, bool) {
	m, err := manifest.Build(root)
	if err != nil {
		return "", false
	}
	return m.Fingerprint(), true
}

// changed reports whether the tree at m.Root differs from the one the run saw.
func changed(m runlog.Meta, fp func(string) (string, bool)) bool {
	cur, ok := fp(m.Root)
	return ok && m.TreeChanged(cur)
}

func result(m runlog.Meta) string {
	switch {
	case m.Error != "":
		return "failed"
	case m.Signal != 0:
		return fmt.Sprintf("signal %d", m.Signal)
	}
	return fmt.Sprintf("exit %d", m.Code)
}

// shortSHA is the first 12 digits of a commit sha.
func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// duration formats a run's duration as the trailer does.
func duration(ms int64) string { return fmt.Sprintf("%.1fs", float64(ms)/1000) }

// syncDuration formats a sync time as the start line does.
func syncDuration(ms int64) string { return fmt.Sprintf("%.2fs", float64(ms)/1000) }

func writeRuns(out io.Writer, ms []runlog.Meta, fp func(string) (string, bool)) {
	if len(ms) == 0 {
		_, _ = fmt.Fprintln(out, "no runs recorded")
		return
	}
	type current struct {
		fp string
		ok bool
	}
	seen := make(map[string]current)
	cached := func(root string) (string, bool) {
		if c, ok := seen[root]; ok {
			return c.fp, c.ok
		}
		f, ok := fp(root)
		seen[root] = current{f, ok}
		return f, ok
	}
	for _, m := range ms {
		s := fmt.Sprintf("%s  %s  %s  %s  %s", m.ID, m.Host, result(m), duration(m.DurationMS), strings.Join(m.Argv, " "))
		if m.Commit != "" {
			s += "  (commit " + shortSHA(m.Commit) + ")"
		}
		if changed(m, cached) {
			s += "  " + treeChangedNote
		}
		_, _ = fmt.Fprintln(out, s)
	}
}

func writeLast(out io.Writer, store *runlog.Store, m runlog.Meta, fp func(string) (string, bool)) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format+"\n", a...) }
	p("run:      %s", m.ID)
	p("command:  %s", strings.Join(m.Argv, " "))
	if m.Commit != "" {
		p("commit:   %s", m.Commit)
	}
	if len(m.Overlays) > 0 {
		p("overlays: %s", strings.Join(m.Overlays, ", "))
	}
	p("cwd:      %s", m.Cwd)
	p("host:     %s", m.Host)
	p("started:  %s", time.UnixMilli(m.StartUnixMS).Format(time.RFC3339))
	p("duration: %s (sync %s)", duration(m.DurationMS), syncDuration(m.SyncMS))
	p("result:   %s", result(m))
	if m.Error != "" {
		p("error:    %s", m.Error)
	}
	if len(m.Modified) > 0 {
		p("modified: %s", strings.Join(m.Modified, ", "))
	}
	p("log:      %s", store.LogPath(m.ID))
	if changed(m, fp) {
		p("%s", treeChangedNote)
	}
}
