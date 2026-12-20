package remote

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	mtimeFile        = "mtimes.json"
	mtimePendingNote = "previous sync to this copy did not finish; build outputs may be stale — run 'sendaway forget' to start clean"
)

// mtimeRecord says a path arrived with the local mtime Local and was raised
// on the host to Bumped. Times are Unix nanoseconds.
type mtimeRecord struct {
	Size   int64 `json:"s"`
	Local  int64 `json:"l"`
	Bumped int64 `json:"b"`
}

// mtimeState is the mtimes.json state file. Pending is set from before the
// push until the adjustment after it is stored.
type mtimeState struct {
	Pending bool                   `json:"pending"`
	Files   map[string]mtimeRecord `json:"files"`
}

// readMtimeState loads the state. An unreadable or corrupt file reads as
// empty, which only costs one more transfer of the recorded files.
func readMtimeState(dir string) mtimeState {
	var st mtimeState
	data, err := os.ReadFile(filepath.Join(dir, mtimeFile))
	if err == nil && json.Unmarshal(data, &st) != nil {
		st = mtimeState{}
	}
	if st.Files == nil {
		st.Files = make(map[string]mtimeRecord)
	}
	return st
}

// writeMtimeState stores st, removing the file when it holds nothing.
func writeMtimeState(dir string, st mtimeState) error {
	name := filepath.Join(dir, mtimeFile)
	if !st.Pending && len(st.Files) == 0 {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeFileAtomic(name, data)
}

// mtimeNote reports a failed mtime step; the run goes on.
func (ss *session) mtimeNote(err error) {
	ss.note("cannot adjust mtimes: " + err.Error())
}

// mtimeSet sets both atime and mtime of name to ns.
func mtimeSet(name string, ns int64) error {
	t := time.Unix(0, ns)
	return os.Chtimes(name, t, t)
}

// mtimeRestore puts the recorded files that are still as the host left them
// back to their local mtime, so the push's quick check skips them, and marks
// the state pending. It returns the records kept.
func (ss *session) mtimeRestore(root, dir string, manifest []string) map[string]mtimeRecord {
	st := readMtimeState(dir)
	if st.Pending {
		ss.note(mtimePendingNote)
	}
	cur := make(map[string]bool, len(manifest))
	for _, p := range manifest {
		cur[p] = true
	}
	kept := make(map[string]mtimeRecord)
	var firstErr error
	for p, r := range st.Files {
		if !cur[p] {
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(p))
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Size() != r.Size {
			continue
		}
		mt := info.ModTime().UnixNano()
		if mt != r.Bumped && mt != r.Local {
			continue
		}
		if mt != r.Local {
			if err := mtimeSet(full, r.Local); err != nil {
				firstErr = cmp.Or(firstErr, err)
				continue
			}
		}
		kept[p] = r
	}
	if err := writeMtimeState(dir, mtimeState{Pending: true, Files: kept}); err != nil {
		firstErr = cmp.Or(firstErr, err)
	}
	if firstErr != nil {
		ss.mtimeNote(firstErr)
	}
	return kept
}

// mtimeAdjust raises the regular files the push replaced to now when their
// mtime is older, and puts kept files the push left alone back to their
// raised mtime. With a previous manifest, a file absent before the push counts
// as replaced, so a reappearing path is newer than stale build outputs; on a
// first sync such files keep the mtime they arrived with.
func (ss *session) mtimeAdjust(root, dir string, manifest []string, pre map[string]stamp, kept map[string]mtimeRecord, hadManifest bool) {
	now := time.Now()
	post := stampFiles(root, manifest)
	files := make(map[string]mtimeRecord)
	for _, p := range manifest {
		b, okB := post[p]
		if !okB || !b.mode.IsRegular() {
			continue
		}
		switch a, okA := pre[p]; {
		case !okA:
			if !hadManifest {
				continue
			}
		case !a.mode.IsRegular():
			continue
		case a.size == b.size && a.mtime.Equal(b.mtime):
			if r, ok := kept[p]; ok {
				files[p] = r
			}
			continue
		}
		if b.mtime.Before(now) {
			files[p] = mtimeRecord{Size: b.size, Local: b.mtime.UnixNano(), Bumped: now.UnixNano()}
		}
	}

	var firstErr error
	// Stored before the files change, so a crash in between still restores.
	if err := writeMtimeState(dir, mtimeState{Files: files}); err != nil {
		firstErr = err
	}
	rewrite := false
	for p, r := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := mtimeSet(full, r.Bumped); err != nil {
			firstErr = cmp.Or(firstErr, err)
			continue
		}
		// A coarse-grained filesystem may store a different value.
		if info, err := os.Lstat(full); err == nil && info.ModTime().UnixNano() != r.Bumped {
			r.Bumped = info.ModTime().UnixNano()
			files[p] = r
			rewrite = true
		}
	}
	if rewrite {
		if err := writeMtimeState(dir, mtimeState{Files: files}); err != nil {
			firstErr = cmp.Or(firstErr, err)
		}
	}
	if firstErr != nil {
		ss.mtimeNote(firstErr)
	}
}
