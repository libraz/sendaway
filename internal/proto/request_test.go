package proto

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestRequestValidate(t *testing.T) {
	base := func() Request {
		return Request{
			Op:        OpExec,
			Argv:      []string{"make", "test"},
			Manifest:  []string{"a", "b/c"},
			Pull:      []string{"dist/wasm"},
			Artifacts: []string{"build/Testing/LastTest.log"},
		}
	}
	cases := []struct {
		name   string
		mutate func(*Request)
		ok     bool
	}{
		{"valid", func(*Request) {}, true},
		{"fetch without argv", func(r *Request) {
			r.Op = OpFetch
			r.Argv = nil
		}, true},
		{"forget without argv", func(r *Request) {
			r.Op = OpForget
			r.Argv = nil
		}, true},
		{"min_free zero", func(r *Request) { r.MinFree = 0 }, true},
		{"min_free positive", func(r *Request) { r.MinFree = 20 << 30 }, true},
		{"min_free negative", func(r *Request) { r.MinFree = -1 }, false},
		{"empty op", func(r *Request) { r.Op = "" }, false},
		{"unknown op", func(r *Request) { r.Op = "run" }, false},
		{"exec without argv", func(r *Request) { r.Argv = nil }, false},
		{"argv not UTF-8", func(r *Request) { r.Argv = []string{"make", "\xff"} }, false},
		{"argv[0] contains =", func(r *Request) { r.Argv = []string{"FOO=1", "make"} }, false},
		{"argv[1] contains =", func(r *Request) { r.Argv = []string{"make", "FOO=1"} }, true},
		{"manifest empty path", func(r *Request) { r.Manifest = []string{""} }, false},
		{"manifest absolute", func(r *Request) { r.Manifest = []string{"/etc/passwd"} }, false},
		{"manifest dot-dot", func(r *Request) { r.Manifest = []string{"a/../../x"} }, false},
		{"manifest NUL", func(r *Request) { r.Manifest = []string{"a\x00b"} }, false},
		{"manifest dots inside a name", func(r *Request) { r.Manifest = []string{"a..b/c..", "./x"} }, true},
		{"pull dot-dot", func(r *Request) { r.Pull = []string{".."} }, false},
		{"pull absolute", func(r *Request) { r.Pull = []string{"/tmp"} }, false},
		{"artifacts NUL", func(r *Request) { r.Artifacts = []string{"x\x00"} }, false},
		{"artifacts dot-dot", func(r *Request) { r.Artifacts = []string{"build/../../etc"} }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := base()
			tc.mutate(&r)
			err := r.Validate()
			if (err == nil) != tc.ok {
				t.Fatalf("Validate() error = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestValidatePs(t *testing.T) {
	cases := []struct {
		name string
		req  Request
		want string
	}{
		{"empty argv", Request{Op: OpPs}, ""},
		{"argv", Request{Op: OpPs, Argv: []string{"x"}}, "ps: argv must be empty"},
		{"label", Request{Op: OpPs, Label: "x"}, "label: only for exec"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkValidate(t, tc.req, tc.want)
		})
	}
}

func TestValidateLabel(t *testing.T) {
	exec := func(label string) Request {
		return Request{Op: OpExec, Argv: []string{"make"}, Label: label}
	}
	cases := []struct {
		name string
		req  Request
		want string
	}{
		{"empty", exec(""), ""},
		{"64 bytes", exec(strings.Repeat("a", 64)), ""},
		{"65 bytes", exec(strings.Repeat("a", 65)), "label: longer than 64 bytes"},
		{"64 bytes of multibyte", exec(strings.Repeat("\u3042", 21) + "a"), ""},
		{"invalid UTF-8", exec("a\xffb"), "label: not valid UTF-8"},
		{"newline", exec("a\nb"), "label: contains a control character"},
		{"DEL", exec("a\x7fb"), "label: contains a control character"},
		{"C1", exec("a\u0085b"), "label: contains a control character"},
		{"bidi override", exec("a\u202eb"), "label: contains a control character"},
		{"plain space and unicode", exec("make test* \u3042"), ""},
		{"fetch with label", Request{Op: OpFetch, Label: "fetch"}, "label: only for exec"},
		{"forget with label", Request{Op: OpForget, Label: "forget"}, "label: only for exec"},
		{"fetch without label", Request{Op: OpFetch}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkValidate(t, tc.req, tc.want)
		})
	}
}

func TestValidateRun(t *testing.T) {
	cases := []struct {
		name string
		run  string
		ok   bool
	}{
		{"empty", "", true},
		{"typical", "r-20261220-101500-ab12", true},
		{"all allowed classes", "aZ09._-", true},
		{"64 bytes", strings.Repeat("a", 64), true},
		{"65 bytes", strings.Repeat("a", 65), false},
		{"dot", ".", false},
		{"dot-dot", "..", false},
		{"dot prefix", ".a", true},
		{"three dots", "...", true},
		{"slash", "a/b", false},
		{"backslash", `a\b`, false},
		{"space", "a b", false},
		{"NUL", "a\x00b", false},
		{"newline", "a\nb", false},
		{"non-ASCII", "a\u3042", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Request{Op: OpExec, Argv: []string{"make"}, Run: tc.run}
			err := r.Validate()
			if (err == nil) != tc.ok {
				t.Fatalf("Validate() error = %v, want ok=%v", err, tc.ok)
			}
			if err != nil && !strings.HasPrefix(err.Error(), "run: ") {
				t.Fatalf("error %q lacks the run: prefix", err)
			}
		})
	}
}

func TestCleanText(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain", "make test*", "make test*"},
		{"empty", "", ""},
		{"non-ASCII kept", "\u3042 caf\u00e9", "\u3042 caf\u00e9"},
		{"tab", "a\tb", "a b"},
		{"newline and CR", "a\r\nb", "a  b"},
		{"NUL", "a\x00b", "a b"},
		{"ESC", "a\x1b[31mb", "a [31mb"},
		{"DEL", "a\x7fb", "a b"},
		{"C1 low", "a\u0080b", "a b"},
		{"C1 high", "a\u009fb", "a b"},
		{"NBSP kept", "a\u00a0b", "a\u00a0b"},
		{"LRM", "a\u200eb", "a b"},
		{"RLM", "a\u200fb", "a b"},
		{"ALM", "a\u061cb", "a b"},
		{"embeddings and overrides", "\u202a\u202b\u202c\u202d\u202e", "     "},
		{"isolates", "\u2066\u2067\u2068\u2069", "    "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CleanText(tc.in); got != tc.want {
				t.Fatalf("CleanText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestPsReportJSON(t *testing.T) {
	rep := PsReport{
		NowUnixMs: 1000,
		CPUs:      32,
		Load:      "18.20",
		Copies: []PsCopy{
			{Root: "/r/a", UsedUnixMs: 900, Held: true, Run: "r-1", StartedUnixMs: 800, Label: "make test", Status: "stage 4/12"},
			{Root: "/r/b", UsedUnixMs: 500, Missing: true},
		},
	}
	got, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"now_unix_ms":1000,"cpus":32,"load":"18.20","copies":[` +
		`{"root":"/r/a","used_unix_ms":900,"held":true,"run":"r-1","started_unix_ms":800,"label":"make test","status":"stage 4/12"},` +
		`{"root":"/r/b","used_unix_ms":500,"held":false,"missing":true}]}`
	if string(got) != want {
		t.Fatalf("json = %s\nwant   %s", got, want)
	}
	var back PsReport
	if err := json.Unmarshal(got, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, rep) {
		t.Fatalf("round trip = %+v, want %+v", back, rep)
	}
}

// checkValidate fails unless Validate's error text equals want ("" meaning no error).
func checkValidate(t *testing.T, r Request, want string) {
	t.Helper()
	got := ""
	if err := r.Validate(); err != nil {
		got = err.Error()
	}
	if got != want {
		t.Fatalf("Validate() = %q, want %q", got, want)
	}
}
