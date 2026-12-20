package export

import (
	"cmp"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/libraz/sendaway/internal/lock"
	"github.com/libraz/sendaway/internal/runlog"
)

// Remove deletes the export of the host copy at remote unless its local lock
// is held, in which case it reports false and leaves the export in place.
func Remove(state, remote string, holder []byte) (bool, error) {
	key := Key(remote)
	dir := filepath.Join(state, exportsDir, key)
	_, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return removeLocked(state, key, dir, holder)
}

// Prune deletes the exports other than self that were last used more than
// runlog.MaxAge before now and whose local lock is free. Last use is the
// mtime of state.json, or of the export directory when state.json is missing.
func Prune(state, self string, holder []byte, now time.Time) error {
	exports := filepath.Join(state, exportsDir)
	entries, err := os.ReadDir(exports)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var first error
	for _, e := range entries {
		if !e.IsDir() || !isKey(e.Name()) || e.Name() == self {
			continue
		}
		dir := filepath.Join(exports, e.Name())
		used, err := lastUse(dir)
		if err != nil {
			first = cmp.Or(first, err)
			continue
		}
		if now.Sub(used) <= runlog.MaxAge {
			continue
		}
		if _, err := removeLocked(state, e.Name(), dir, holder); err != nil {
			first = cmp.Or(first, err)
		}
	}
	return first
}

func lastUse(dir string) (time.Time, error) {
	fi, err := os.Stat(filepath.Join(dir, stateName))
	if errors.Is(err, fs.ErrNotExist) {
		fi, err = os.Stat(dir)
	}
	if err != nil {
		return time.Time{}, err
	}
	return fi.ModTime(), nil
}

// removeLocked deletes dir while holding the local lock of key, reporting
// false when another holder has the lock.
func removeLocked(state, key, dir string, holder []byte) (bool, error) {
	if err := os.MkdirAll(filepath.Join(state, locksDir), 0o700); err != nil {
		return false, err
	}
	l, ok, err := lock.TryAcquire(LockPath(state, key), holder)
	if err != nil || !ok {
		return false, err
	}
	defer func() { _ = l.Release() }()
	if err := os.RemoveAll(dir); err != nil {
		return false, err
	}
	return true, nil
}

func isKey(name string) bool {
	if len(name) != 16 {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil && strings.ToLower(name) == name
}
