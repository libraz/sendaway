package remote

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/libraz/sendaway/internal/lock"
	"github.com/libraz/sendaway/internal/proto"
)

const (
	// procLoadavg is the kernel's load average file on Linux.
	procLoadavg = "/proc/loadavg"
	// statusReadMax bounds the bytes of a status file that are read.
	statusReadMax = 4 << 10
	// statusMaxRunes bounds a reported status line; longer ones end in "…".
	statusMaxRunes = 80
)

// psReport describes every copy recorded in the state directory: held ones
// first by start time, then idle ones by last use, newest first.
func (s *Server) psReport() (proto.PsReport, error) {
	repos, err := s.reposDir()
	if err != nil {
		return proto.PsReport{}, err
	}
	rep := proto.PsReport{
		CPUs:   runtime.NumCPU(),
		Load:   readLoad(cmp.Or(s.loadavgFile, procLoadavg)),
		Copies: []proto.PsCopy{},
	}
	for _, c := range s.listCopies(repos) {
		rep.Copies = append(rep.Copies, psCopy(c))
	}
	slices.SortFunc(rep.Copies, func(a, b proto.PsCopy) int {
		switch {
		case a.Held != b.Held:
			if a.Held {
				return -1
			}
			return 1
		case a.Held:
			return cmp.Or(cmp.Compare(a.StartedUnixMs, b.StartedUnixMs), cmp.Compare(a.Root, b.Root))
		}
		return cmp.Or(cmp.Compare(b.UsedUnixMs, a.UsedUnixMs), cmp.Compare(a.Root, b.Root))
	})
	rep.NowUnixMs = time.Now().UnixMilli()
	return rep, nil
}

// psCopy describes one copy. A held lock whose holder record does not parse
// still reports the copy as held.
func psCopy(c candidate) proto.PsCopy {
	pc := proto.PsCopy{Root: c.root, UsedUnixMs: c.used.UnixMilli()}
	if _, err := os.Lstat(c.root); err != nil {
		pc.Missing = true
	}
	held, holder, err := lock.Probe(filepath.Join(c.dir, lockFile))
	if err != nil || !held {
		return pc
	}
	pc.Held = true
	var h lockHolder
	if json.Unmarshal(holder, &h) != nil {
		return pc
	}
	pc.Run, pc.StartedUnixMs, pc.Label = h.Run, h.StartedUnixMs, h.Label
	pc.Status = readStatus(c.dir, h.Run)
	return pc
}

// readLoad returns the first field of a loadavg file, or "" when it cannot be
// read or is not a number.
func readLoad(name string) string {
	b, err := os.ReadFile(name)
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return ""
	}
	if _, err := strconv.ParseFloat(fields[0], 64); err != nil {
		return ""
	}
	return fields[0]
}

// validRun reports whether run is a non-empty id that a request may carry,
// and so a safe name inside the status directory.
func validRun(run string) bool {
	return run != "" && (&proto.Request{Op: proto.OpPs, Run: run}).Validate() == nil
}

// readStatus returns the first line of run's status file in the state
// directory dir, cleaned for display, or "" when there is none. Only a
// regular file is read, so a FIFO cannot stall the caller.
func readStatus(dir, run string) string {
	if !validRun(run) {
		return ""
	}
	name := filepath.Join(dir, statusDir, run)
	if info, err := os.Lstat(name); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	// The flags keep a file swapped in after the Lstat from blocking or redirecting the open.
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	buf := make([]byte, statusReadMax)
	n, _ := io.ReadFull(f, buf)
	line := buf[:n]
	if i := bytes.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	s := strings.TrimSpace(proto.CleanText(strings.ToValidUTF8(string(line), "\uFFFD")))
	if utf8.RuneCountInString(s) > statusMaxRunes {
		s = string([]rune(s)[:statusMaxRunes]) + "…"
	}
	return s
}
