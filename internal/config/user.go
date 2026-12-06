package config

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// Route sends projects under Path to Host.
type Route struct {
	Path string // absolute, symlink-resolved
	Host string
}

// Byte multiples used by size parsing and formatting.
const (
	mib = 1 << 20
	gib = 1 << 30
)

// DefaultMinFree is the free space, in bytes, the build host keeps when
// min_free is absent.
const DefaultMinFree int64 = 20 * gib

// User is the decoded per-user configuration. LoadUser and ParseUser apply the
// defaults, so a hand-built zero value has the free-space check disabled.
type User struct {
	Host      string
	Routes    []Route
	SSHConfig string // "~" expanded; empty means ssh's default
	// MinFree is the free space in bytes the build host keeps before a run;
	// 0 disables the check.
	MinFree int64
}

// DefaultUserPath returns ${XDG_CONFIG_HOME:-~/.config}/sendaway/config.yml.
func DefaultUserPath() (string, error) {
	dir, err := XDGDir("XDG_CONFIG_HOME", ".config")
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.yml"), nil
}

// XDGDir returns ${env:-~/fallback}/sendaway, where fallback is slash-separated
// and relative to the home directory.
func XDGDir(env, fallback string) (string, error) {
	base := os.Getenv(env)
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, filepath.FromSlash(fallback))
	}
	return filepath.Join(base, "sendaway"), nil
}

// LoadUser reads and validates the user configuration at file. A missing file
// yields an empty User.
func LoadUser(file string) (*User, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return ParseUser(file, nil)
	}
	if err != nil {
		return nil, err
	}
	return ParseUser(file, data)
}

// ParseUser validates data as a user configuration; name is used in error
// messages.
func ParseUser(name string, data []byte) (*User, error) {
	p := &parser{file: name}
	root, err := p.root(data)
	if err != nil {
		return nil, err
	}
	u := &User{MinFree: DefaultMinFree}
	if root == nil {
		return u, nil
	}
	err = p.fields(root, func(key string, v *yaml.Node) (bool, error) {
		var err error
		switch key {
		case "host":
			u.Host, err = p.host(v, "host")
		case "routes":
			u.Routes, err = p.routes(v)
		case "min_free":
			if isNull(v) {
				return true, nil
			}
			u.MinFree, err = p.size(v, "min_free")
		case "ssh_config":
			if isNull(v) {
				return true, nil
			}
			u.SSHConfig, err = p.sshConfig(v)
		default:
			return false, nil
		}
		return true, err
	})
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (p *parser) sshConfig(n *yaml.Node) (string, error) {
	s, err := p.scalar(n, "ssh_config")
	if err != nil {
		return "", err
	}
	if s, err = expandHome(s); err != nil {
		return "", p.errf(n, "%v", err)
	}
	return s, nil
}

func (p *parser) host(n *yaml.Node, what string) (string, error) {
	if isNull(n) {
		return "", nil
	}
	h, err := p.scalar(n, what)
	if err != nil {
		return "", err
	}
	switch {
	case h == "":
		return "", p.errf(n, "%s must not be empty", what)
	case strings.HasPrefix(h, "-"):
		return "", p.errf(n, "%s %q must not start with \"-\"", what, h)
	case strings.ContainsFunc(h, unicode.IsSpace):
		return "", p.errf(n, "%s %q must not contain whitespace", what, h)
	}
	return h, nil
}

// sizeUnits maps the accepted size units to their byte counts.
var sizeUnits = map[string]int64{"B": 1, "KiB": 1 << 10, "MiB": mib, "GiB": gib, "TiB": 1 << 40}

var sizeForm = regexp.MustCompile(`^(-?[0-9]+)([A-Za-z]*)$`)

// size parses a byte count written as an integer with a binary unit. A bare 0
// is accepted without a unit.
func (p *parser) size(n *yaml.Node, what string) (int64, error) {
	s, err := p.scalar(n, what)
	if err != nil {
		return 0, err
	}
	m := sizeForm.FindStringSubmatch(s)
	if m == nil {
		return 0, p.errf(n, "%s %q must be an integer with a unit (B, KiB, MiB, GiB, TiB), e.g. 20GiB", what, s)
	}
	num, err := strconv.ParseInt(m[1], 10, 64)
	switch {
	case err != nil && !strings.HasPrefix(m[1], "-"):
		return 0, p.errf(n, "%s %q is too large", what, s)
	case err != nil || num < 0:
		return 0, p.errf(n, "%s %q must not be negative", what, s)
	case num == 0 && m[2] == "":
		return 0, nil
	case m[2] == "":
		return 0, p.errf(n, "%s %q needs a unit (B, KiB, MiB, GiB, TiB)", what, s)
	}
	mult, ok := sizeUnits[m[2]]
	if !ok {
		return 0, p.errf(n, "%s %q has an unknown unit %q (use B, KiB, MiB, GiB or TiB)", what, s, m[2])
	}
	if num > math.MaxInt64/mult {
		return 0, p.errf(n, "%s %q is too large", what, s)
	}
	return num * mult, nil
}

// FormatSize renders a byte count with one decimal in GiB, or in MiB below 1 GiB.
func FormatSize[T ~int64 | ~uint64](b T) string {
	if b >= gib {
		return fmt.Sprintf("%.1f GiB", float64(b)/gib)
	}
	return fmt.Sprintf("%.1f MiB", float64(b)/mib)
}

func (p *parser) routes(n *yaml.Node) ([]Route, error) {
	var out []Route
	seen := map[string]bool{}
	err := p.each(n, yaml.MappingNode, "routes must be a list", "a route must be a mapping with path and host", func(c *yaml.Node) error {
		var r Route
		var pathNode *yaml.Node
		err := p.fields(c, func(key string, v *yaml.Node) (bool, error) {
			var err error
			switch key {
			case "path":
				pathNode = v
				r.Path, err = p.scalar(v, "path")
			case "host":
				r.Host, err = p.host(v, "host")
			default:
				return false, nil
			}
			return true, err
		})
		if err != nil {
			return err
		}
		if pathNode == nil || r.Path == "" {
			return p.errf(c, "a route needs a path")
		}
		if r.Host == "" {
			return p.errf(c, "a route needs a host")
		}
		if r.Path, err = resolveRoutePath(r.Path); err != nil {
			return p.errf(pathNode, "%v", err)
		}
		if seen[r.Path] {
			return p.errf(pathNode, "duplicate route path %q", r.Path)
		}
		seen[r.Path] = true
		out = append(out, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// expandHome expands a leading "~" or "~/".
func expandHome(s string) (string, error) {
	if s != "~" && !strings.HasPrefix(s, "~/") {
		return s, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, s[1:]), nil
}

// resolveRoutePath expands "~" and resolves symlinks. A path that does not
// exist is kept cleaned, since no existing root can lie under it.
func resolveRoutePath(s string) (string, error) {
	s, err := expandHome(s)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(s) {
		return "", errors.New("route path must be absolute or start with ~/")
	}
	s = filepath.Clean(s)
	if r, err := filepath.EvalSymlinks(s); err == nil {
		return r, nil
	}
	return s, nil
}

// HostFor returns the host for a normalized (symlink-resolved) project root:
// the route sharing the most leading path components with root, else the
// default host. It returns "" when neither applies.
func (u *User) HostFor(root string) string {
	best, bestLen := u.Host, -1
	for _, r := range u.Routes {
		if len(r.Path) > bestLen && hasPathPrefix(root, r.Path) {
			best, bestLen = r.Host, len(r.Path)
		}
	}
	return best
}

func hasPathPrefix(root, prefix string) bool {
	if root == prefix {
		return true
	}
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(root, prefix)
}
