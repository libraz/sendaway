package proto

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Request operations accepted in Request.Op.
const (
	OpExec   = "exec"
	OpFetch  = "fetch"
	OpForget = "forget"
	OpPs     = "ps"
)

// MaxRunLen and MaxLabelLen are the longest Request.Run and Request.Label in bytes.
const (
	MaxRunLen   = 64
	MaxLabelLen = 64
)

// Hello is the body of the TypeHello frame that the remote side sends first.
type Hello struct {
	Protocol   int    `json:"protocol"`
	Version    string `json:"version"`
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	TimeUnixMs int64  `json:"time_unix_ms"`
}

// Request is the JSON line the shim writes after receiving Hello.
// Manifest, Pull and Artifacts hold root-relative paths.
type Request struct {
	Protocol    int               `json:"protocol"`
	Op          string            `json:"op"`
	Run         string            `json:"run"`
	Root        string            `json:"root"`
	Cwd         string            `json:"cwd"`
	Argv        []string          `json:"argv"`
	Env         map[string]string `json:"env"`
	Manifest    []string          `json:"manifest"`
	Prepare     []PrepareRule     `json:"prepare"`
	Pull        []string          `json:"pull"`
	Artifacts   []string          `json:"artifacts"`
	MergeOutput bool              `json:"merge_output"`
	SentUnixMs  int64             `json:"sent_unix_ms"`
	// MinFree is the free space in bytes the host must keep before an exec;
	// 0 means no check.
	MinFree int64 `json:"min_free"`
	// Label is a short description of the command shown by ps; exec only.
	Label string `json:"label"`
}

// PrepareRule runs Run in the root when the contents of the files in When change.
type PrepareRule struct {
	When []string `json:"when"`
	Run  []string `json:"run"`
}

// PsReport is the body of the TypeInfo frame answering OpPs.
type PsReport struct {
	NowUnixMs int64 `json:"now_unix_ms"` // host clock when the report was built
	CPUs      int   `json:"cpus"`
	// Load is the first field of /proc/loadavg; empty when unreadable or malformed.
	Load   string   `json:"load"`
	Copies []PsCopy `json:"copies"`
}

// PsCopy describes one remote copy of a project.
type PsCopy struct {
	Root          string `json:"root"`
	UsedUnixMs    int64  `json:"used_unix_ms"` // last start of an exec or fetch
	Held          bool   `json:"held"`
	Missing       bool   `json:"missing,omitempty"` // the state directory names a root that no longer exists
	Run           string `json:"run,omitempty"`
	StartedUnixMs int64  `json:"started_unix_ms,omitempty"`
	Label         string `json:"label,omitempty"`
	Status        string `json:"status,omitempty"`
}

// Exit is the body of the TypeExit frame, which ends a run.
// A non-empty Error reports a sendaway-side failure, and Code is then meaningless.
type Exit struct {
	Code     int        `json:"code"`
	Signal   int        `json:"signal"`
	Modified []string   `json:"modified"`
	Collect  []string   `json:"collect"`
	Rejected []Rejected `json:"rejected"`
	Error    string     `json:"error"`
}

// Rejected is a path that pull or artifacts refused to collect, with the reason.
type Rejected struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Validate checks the fields of a request that come from the shim.
// It does not check Protocol; the remote side compares that itself.
func (r *Request) Validate() error {
	if r.MinFree < 0 {
		return fmt.Errorf("min_free %d is negative", r.MinFree)
	}
	if err := checkRun(r.Run); err != nil {
		return fmt.Errorf("run: %w", err)
	}
	switch r.Op {
	case OpExec:
		if len(r.Argv) == 0 {
			return errors.New("exec: argv is empty")
		}
		if err := checkLabel(r.Label); err != nil {
			return fmt.Errorf("label: %w", err)
		}
	case OpPs:
		if len(r.Argv) != 0 {
			return errors.New("ps: argv must be empty")
		}
	case OpFetch, OpForget:
	default:
		return fmt.Errorf("unknown op %q", r.Op)
	}
	if r.Op != OpExec && r.Label != "" {
		return errors.New("label: only for exec")
	}
	for i, a := range r.Argv {
		if !utf8.ValidString(a) {
			return fmt.Errorf("argv[%d]: not valid UTF-8", i)
		}
	}
	if len(r.Argv) > 0 && strings.Contains(r.Argv[0], "=") {
		return fmt.Errorf("argv[0] %q contains '='", r.Argv[0])
	}
	if err := checkPaths("manifest", r.Manifest); err != nil {
		return err
	}
	if err := checkPaths("pull", r.Pull); err != nil {
		return err
	}
	return checkPaths("artifacts", r.Artifacts)
}

// checkRun accepts an empty run id or one of at most MaxRunLen bytes from [A-Za-z0-9._-], other than "." and "..".
func checkRun(run string) error {
	switch {
	case run == "":
		return nil
	case len(run) > MaxRunLen:
		return fmt.Errorf("longer than %d bytes", MaxRunLen)
	case run == "." || run == "..":
		return fmt.Errorf("%q is not a valid id", run)
	}
	for _, c := range run {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
		if !ok {
			return fmt.Errorf("%q has a character outside [A-Za-z0-9._-]", run)
		}
	}
	return nil
}

// checkLabel accepts a label of at most MaxLabelLen bytes that is valid UTF-8 and unchanged by CleanText.
func checkLabel(label string) error {
	switch {
	case len(label) > MaxLabelLen:
		return fmt.Errorf("longer than %d bytes", MaxLabelLen)
	case !utf8.ValidString(label):
		return errors.New("not valid UTF-8")
	case CleanText(label) != label:
		return errors.New("contains a control character")
	}
	return nil
}

// CleanText replaces control characters (C0, DEL, C1) and bidirectional controls with a space.
func CleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, s)
}

// checkPaths applies CheckRelPath to every entry of a path list named field.
func checkPaths(field string, paths []string) error {
	for _, p := range paths {
		if err := CheckRelPath(p); err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
	}
	return nil
}

// CheckRelPath accepts a non-empty, root-relative, slash-separated path with no NUL and no ".." component.
func CheckRelPath(p string) error {
	switch {
	case p == "":
		return errors.New("empty path")
	case strings.ContainsRune(p, 0):
		return fmt.Errorf("path %q contains NUL", p)
	case strings.HasPrefix(p, "/"):
		return fmt.Errorf("path %q is absolute", p)
	}
	if slices.Contains(strings.Split(p, "/"), "..") {
		return fmt.Errorf("path %q contains a .. component", p)
	}
	return nil
}
