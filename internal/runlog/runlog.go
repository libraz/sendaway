// Package runlog stores one directory per run under <state>/runs and prunes old ones.
package runlog

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"
)

const (
	// MaxRuns is the number of newest runs kept.
	MaxRuns = 100
	// MaxAge is how long a run is kept.
	MaxAge = 14 * 24 * time.Hour

	idTimeLayout = "20060102-150405"
	idPrefix     = "r-"
	metaName     = "meta.json"
	logName      = "output.log"
	artifactsDir = "artifacts"
	fetchedDir   = "fetched"
)

var runIDPattern = regexp.MustCompile(`^r-[0-9]{8}-[0-9]{6}-[0-9a-f]{4}$`)

// ErrNoRuns is returned by Latest when nothing has been recorded.
var ErrNoRuns = errors.New("no runs recorded")

// Meta is the content of meta.json. It never holds environment variables.
type Meta struct {
	ID          string   `json:"id"`
	Argv        []string `json:"argv"`
	Cwd         string   `json:"cwd"`
	Root        string   `json:"root"`
	Slot        int      `json:"slot,omitempty"`
	Host        string   `json:"host"`
	StartUnixMS int64    `json:"start_unix_ms"`
	DurationMS  int64    `json:"duration_ms"`
	SyncMS      int64    `json:"sync_ms"`
	Code        int      `json:"code"`
	Signal      int      `json:"signal,omitempty"`
	Modified    []string `json:"modified,omitempty"`
	// Commit is the full sha of a commit run.
	Commit string `json:"commit,omitempty"`
	// Overlays are the overlay paths exactly as given.
	Overlays []string `json:"overlays,omitempty"`
	// Fingerprint is an opaque tree fingerprint taken before the push.
	Fingerprint string `json:"fingerprint"`
	Error       string `json:"error,omitempty"`
}

// Store manages the runs directory below a state directory.
type Store struct {
	dir string
	now func() time.Time
}

// Open returns a Store rooted at <stateDir>/runs. A nil now uses time.Now.
func Open(stateDir string, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{dir: filepath.Join(stateDir, "runs"), now: now}
}

// Run is a run directory that has been created but not yet recorded.
type Run struct {
	// ID is the run identifier.
	ID string
	// Log receives the full output; Record closes it.
	Log   *os.File
	store *Store
	dir   string
}

// Create makes a new run directory with its artifacts and fetched subdirectories
// and opens output.log for writing.
func (s *Store) Create() (*Run, error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create runs dir: %w", err)
	}
	var suffix [2]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, fmt.Errorf("run id: %w", err)
	}
	id := idPrefix + s.now().UTC().Format(idTimeLayout) + "-" + hex.EncodeToString(suffix[:])
	dir := filepath.Join(s.dir, id)
	for _, d := range []string{dir, filepath.Join(dir, artifactsDir), filepath.Join(dir, fetchedDir)} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return nil, fmt.Errorf("create run dir: %w", err)
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, logName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create output log: %w", err)
	}
	return &Run{ID: id, Log: f, store: s, dir: dir}, nil
}

// Dir returns the run directory.
func (r *Run) Dir() string { return r.dir }

// ArtifactsDir returns the directory for collected artifacts.
func (r *Run) ArtifactsDir() string { return filepath.Join(r.dir, artifactsDir) }

// Record closes the log, writes meta.json for the run (setting m.ID).
func (r *Run) Record(m Meta) error {
	m.ID = r.ID
	closeErr := r.Log.Close()
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("encode meta: %w", err)
	}
	tmp := filepath.Join(r.dir, metaName+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write meta: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(r.dir, metaName)); err != nil {
		return fmt.Errorf("write meta: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("close output log: %w", closeErr)
	}
	return nil
}

// ids returns run ids, newest first.
func (s *Store) ids() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read runs dir: %w", err)
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() {
			if _, ok := idTime(e.Name()); ok {
				ids = append(ids, e.Name())
			}
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	return ids, nil
}

// idTime extracts the start time encoded in a run id.
func idTime(id string) (time.Time, bool) {
	n := len(idPrefix) + len(idTimeLayout)
	if len(id) < n || id[:len(idPrefix)] != idPrefix {
		return time.Time{}, false
	}
	t, err := time.Parse(idTimeLayout, id[len(idPrefix):n])
	return t, err == nil
}

// Prune removes runs past MaxRuns or MaxAge. Only runs with meta.json count
// toward MaxRuns; runs without it are in progress or abandoned and go only past MaxAge.
func (s *Store) Prune() error {
	ids, err := s.ids()
	if err != nil {
		return err
	}
	cutoff := s.now().Add(-MaxAge)
	recorded := 0
	for _, id := range ids {
		t, _ := idTime(id)
		remove := t.Before(cutoff)
		if _, err := os.Stat(filepath.Join(s.dir, id, metaName)); err == nil {
			recorded++
			remove = remove || recorded > MaxRuns
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("prune %s: %w", id, err)
		}
		if !remove {
			continue
		}
		if err := os.RemoveAll(filepath.Join(s.dir, id)); err != nil {
			return fmt.Errorf("prune %s: %w", id, err)
		}
	}
	return nil
}

// Get returns the recorded run with the given id.
func (s *Store) Get(id string) (Meta, error) {
	if !runIDPattern.MatchString(id) {
		return Meta{}, fmt.Errorf("invalid run id %q", id)
	}
	dir := filepath.Join(s.dir, id)
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Meta{}, fmt.Errorf("run %q not found", id)
		}
		return Meta{}, fmt.Errorf("read run %s: %w", id, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, metaName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Meta{}, fmt.Errorf("run %q has no record yet (still running or abandoned)", id)
		}
		return Meta{}, fmt.Errorf("read meta %s: %w", id, err)
	}
	var m Meta
	if err := json.Unmarshal(data, &m); err != nil {
		return Meta{}, fmt.Errorf("parse meta %s: %w", id, err)
	}
	return m, nil
}

// List returns the recorded runs, newest first. Runs without meta.json are skipped.
func (s *Store) List() ([]Meta, error) {
	ids, err := s.ids()
	if err != nil {
		return nil, err
	}
	var out []Meta
	for _, id := range ids {
		data, err := os.ReadFile(filepath.Join(s.dir, id, metaName))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read meta %s: %w", id, err)
		}
		var m Meta
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("parse meta %s: %w", id, err)
		}
		out = append(out, m)
	}
	// Ids order runs only to the second; within one the random suffix decides.
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartUnixMS > out[j].StartUnixMS })
	return out, nil
}

// Latest returns the newest recorded run, or ErrNoRuns.
func (s *Store) Latest() (Meta, error) {
	ms, err := s.List()
	if err != nil {
		return Meta{}, err
	}
	if len(ms) == 0 {
		return Meta{}, ErrNoRuns
	}
	return ms[0], nil
}

// Dir returns the directory of the run with the given id.
func (s *Store) Dir(id string) string { return filepath.Join(s.dir, id) }

// LogPath returns the output log of the run id.
func (s *Store) LogPath(id string) string { return filepath.Join(s.Dir(id), logName) }

// FetchedDir returns the directory for files explicitly fetched into the run id.
func (s *Store) FetchedDir(id string) string { return filepath.Join(s.Dir(id), fetchedDir) }

// TreeChanged reports whether the run's stored fingerprint differs from current.
// A commit run's tree is the commit, so it never reports a change.
func (m Meta) TreeChanged(current string) bool {
	if m.Commit != "" {
		return false
	}
	return m.Fingerprint != current
}
