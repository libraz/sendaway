package remote

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/libraz/sendaway/internal/config"
	"github.com/libraz/sendaway/internal/lock"
	"github.com/libraz/sendaway/internal/proto"
)

// rootFile in a repository state directory records the root it belongs to; its
// mtime is the time of the last exec or fetch.
const rootFile = "root"

// maxRootFile bounds the size of a root record that is read back.
const maxRootFile = 4096

// devID is the st_dev of a path. Its Go type differs per platform, so values
// are only compared for equality.
type devID any

// candidate is a project copy on this host, as named by its root record.
type candidate struct {
	dir  string // state directory
	root string // project root recorded in dir
	used time.Time
}

// freeBytes returns the bytes available to unprivileged users on the
// filesystem holding path.
func (s *Server) freeBytes(path string) (uint64, error) {
	if s.freeSpace != nil {
		return s.freeSpace(path)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return blockBytes(st.Bavail, st.Bsize), nil
}

// blockBytes multiplies a block count by statfs's block size, whose type is
// int64 on linux and uint32 on darwin.
func blockBytes[T int64 | uint32](blocks uint64, size T) uint64 {
	if size <= 0 {
		return 0
	}
	return blocks * uint64(size)
}

// nearestExisting returns p, or its closest ancestor that exists.
func nearestExisting(p string) string {
	for p != "/" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		p = filepath.Dir(p)
	}
	return p
}

func deviceOf(path string) (devID, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return nil, err
	}
	return st.Dev, nil
}

// recordRoot stores root in dir; the new file's mtime marks the use.
func recordRoot(dir, root string) error {
	return writeFileAtomic(filepath.Join(dir, rootFile), []byte(root))
}

// within reports whether p is base or lies below it.
func within(p, base string) bool {
	return p == base || strings.HasPrefix(p, strings.TrimSuffix(base, "/")+"/")
}

// cleanRoot reports whether p is a clean absolute path below /.
func cleanRoot(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && p != "/"
}

// evictable reports whether a copy may be removed to make room for root: it is
// not the current repository, not nested with root, does not hold the state
// directory, and is on root's device.
func evictable(c candidate, curDir, root string, rootDev, candDev devID) bool {
	return c.dir != curDir && !within(c.root, root) && !within(root, c.root) &&
		!within(curDir, c.root) && candDev == rootDev
}

// readCandidate loads the root record of a state directory. A record that is
// not a plain file, not a clean absolute path below /, or whose hash does not
// name dir is rejected, so a tampered record cannot redirect a deletion.
func (s *Server) readCandidate(dir string) (candidate, bool) {
	name := filepath.Join(dir, rootFile)
	fi, err := os.Lstat(name)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxRootFile {
		return candidate{}, false
	}
	b, err := os.ReadFile(name)
	if err != nil {
		return candidate{}, false
	}
	root := string(b)
	if !cleanRoot(root) {
		return candidate{}, false
	}
	if want, err := s.repoDir(root); err != nil || want != dir {
		return candidate{}, false
	}
	return candidate{dir: dir, root: root, used: fi.ModTime()}, true
}

// listCopies returns every copy with a valid root record in the state
// directories under repos, whether or not its root still exists.
func (s *Server) listCopies(repos string) []candidate {
	entries, err := os.ReadDir(repos)
	if err != nil {
		return nil
	}
	var out []candidate
	for _, e := range entries {
		if c, ok := s.readCandidate(filepath.Join(repos, e.Name())); ok {
			out = append(out, c)
		}
	}
	return out
}

// candidates lists the evictable copies, least recently used first.
func (s *Server) candidates(curDir, root string, rootDev devID) []candidate {
	var out []candidate
	for _, c := range s.listCopies(filepath.Dir(curDir)) {
		dev, err := deviceOf(nearestExisting(c.root))
		if err != nil || !evictable(c, curDir, root, rootDev, dev) {
			continue
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b candidate) int {
		return cmp.Or(a.used.Compare(b.used), cmp.Compare(a.dir, b.dir))
	})
	return out
}

// FormatAge renders d in days from 24h, else hours, else minutes.
func FormatAge(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd", int((d+12*time.Hour)/(24*time.Hour)))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", int((d+30*time.Minute)/time.Hour))
	}
	return fmt.Sprintf("%dm", int((d+30*time.Second)/time.Minute))
}

// ensureSpace evicts least-recently-used other copies until the filesystem of
// req.Root has req.MinFree bytes available, or fails when it cannot.
func (ss *session) ensureSpace(req *proto.Request, dir string) error {
	if req.MinFree <= 0 {
		return nil
	}
	minFree := uint64(req.MinFree)
	probe := nearestExisting(req.Root)
	free, err := ss.s.freeBytes(probe)
	if err != nil {
		ss.note(fmt.Sprintf("cannot measure free space on %s: %v", probe, err))
		return nil
	}
	if free >= minFree {
		return nil
	}
	rootDev, err := deviceOf(probe)
	if err != nil {
		ss.note(fmt.Sprintf("cannot stat %s: %v", probe, err))
		return nil
	}

	removed := 0
	for _, c := range ss.s.candidates(dir, req.Root, rootDev) {
		if !ss.evict(c) {
			continue
		}
		removed++
		before := free
		if free, err = ss.s.freeBytes(probe); err != nil {
			ss.note(fmt.Sprintf("cannot measure free space on %s: %v", probe, err))
			return nil
		}
		ss.note(fmt.Sprintf("freed %s (removed %s, last used %s ago)",
			config.FormatSize(free-min(free, before)), c.root, FormatAge(time.Since(c.used))))
		if free >= minFree {
			return nil
		}
	}
	ss.noteCopies(dir, rootDev, probe)
	var clause string
	if removed > 0 {
		clause = fmt.Sprintf("; removed %d other %s", removed, plural(removed, "copy", "copies"))
	}
	return fmt.Errorf("remote disk low: %s free on %s, min_free is %s%s — clean build outputs in this project or lower min_free",
		config.FormatSize(free), probe, config.FormatSize(minFree), clause)
}

// copiesMaxLines bounds the copies listed before a refusal.
const copiesMaxLines = 5

// copiesEntry is a sendaway copy on the filesystem being measured.
type copiesEntry struct {
	root    string
	size    uint64
	used    time.Time
	inUse   bool
	current bool
}

// usageBytes measures the disk space occupied by the tree at root.
func (s *Server) usageBytes(root string) (uint64, error) {
	if s.diskUsage != nil {
		return s.diskUsage(root)
	}
	return usageWalk(root)
}

// usedBytes returns the bytes in use on the filesystem holding path.
func (s *Server) usedBytes(path string) (uint64, error) {
	if s.usedSpace != nil {
		return s.usedSpace(path)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return blockBytes(st.Blocks-st.Bfree, st.Bsize), nil
}

// usageWalk sums allocated blocks under root without following symlinks or
// crossing devices, counting each hard-linked file once. Entries that vanish
// or cannot be read below root are skipped.
func usageWalk(root string) (uint64, error) {
	type inode struct {
		dev devID
		ino uint64
	}
	var total uint64
	var rootDev devID
	seen := map[inode]bool{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil {
			var fi fs.FileInfo
			if fi, err = d.Info(); err == nil {
				st, ok := fi.Sys().(*syscall.Stat_t)
				if !ok {
					return fmt.Errorf("no stat data for %s", p)
				}
				var dev devID = st.Dev
				if p == root {
					rootDev = dev
				} else if dev != rootDev {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if st.Nlink > 1 {
					key := inode{dev, st.Ino}
					if seen[key] {
						return nil
					}
					seen[key] = true
				}
				total += uint64(st.Blocks) * 512 //nolint:gosec // st_blocks is never negative
				return nil
			}
		}
		if p != root && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EACCES)) {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		return err
	})
	return total, err
}

// copiesOn lists every sendaway copy with a record on rootDev whose root
// exists, measured and sorted by size descending, then root ascending. A copy
// whose root cannot be measured is left out.
func (ss *session) copiesOn(curDir string, rootDev devID) []copiesEntry {
	var out []copiesEntry
	for _, c := range ss.s.listCopies(filepath.Dir(curDir)) {
		if _, err := os.Lstat(c.root); err != nil {
			continue
		}
		if dev, err := deviceOf(nearestExisting(c.root)); err != nil || dev != rootDev {
			continue
		}
		size, err := ss.s.usageBytes(c.root)
		if err != nil {
			continue
		}
		ent := copiesEntry{root: c.root, size: size, used: c.used, current: c.dir == curDir}
		if !ent.current {
			held, _, err := lock.Probe(filepath.Join(c.dir, lockFile))
			ent.inUse = err == nil && held
		}
		out = append(out, ent)
	}
	slices.SortFunc(out, func(a, b copiesEntry) int {
		return cmp.Or(cmp.Compare(b.size, a.size), cmp.Compare(a.root, b.root))
	})
	return out
}

// noteCopies tells which copies fill the filesystem of probe: the largest few,
// then the outermost copies' total against the filesystem's used bytes.
func (ss *session) noteCopies(curDir string, rootDev devID, probe string) {
	list := ss.copiesOn(curDir, rootDev)
	if len(list) == 0 {
		return
	}
	ss.note("largest sendaway copies on this filesystem:")
	for _, c := range list[:min(len(list), copiesMaxLines)] {
		flags := ""
		if c.inUse {
			flags += ", in use"
		}
		if c.current {
			flags += ", this copy"
		}
		ss.note(fmt.Sprintf("  %s  %s  (last used %s ago%s)",
			config.FormatSize(c.size), c.root, FormatAge(time.Since(c.used)), flags))
	}
	used, err := ss.s.usedBytes(probe)
	if err != nil {
		return
	}
	var sum uint64
	for _, c := range list {
		if !slices.ContainsFunc(list, func(o copiesEntry) bool { return o.root != c.root && within(c.root, o.root) }) {
			sum += c.size
		}
	}
	ss.note(fmt.Sprintf("sendaway copies hold %s of %s used on %s",
		config.FormatSize(sum), config.FormatSize(used), probe))
}

// evict removes a copy and its state unless its lock is held, and reports
// whether it did. Failures are noted and leave the copy for the next run.
func (ss *session) evict(c candidate) bool {
	l, ok, err := lock.TryAcquire(filepath.Join(c.dir, lockFile), newLockHolder("", "evict"))
	if err != nil {
		ss.note(fmt.Sprintf("cannot lock %s: %v", c.root, err))
		return false
	}
	if !ok {
		return false
	}
	defer func() { _ = l.Release() }()
	for _, p := range []string{c.root, c.dir} {
		if err := os.RemoveAll(p); err != nil {
			ss.note(fmt.Sprintf("cannot remove %s: %v", p, err))
			return false
		}
	}
	return true
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
