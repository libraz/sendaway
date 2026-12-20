package run

import (
	"runtime"
	"testing"

	"github.com/libraz/sendaway/internal/proto"
)

func TestPsQuery(t *testing.T) {
	f := newFixture(t)
	out := tempFile(t, "out")
	if o := f.runRemote(out, out, nil, "true"); o != (Outcome{}) {
		t.Fatalf("run outcome = %+v\n%s", o, readAll(t, out))
	}

	t.Run("report", func(t *testing.T) {
		errf := tempFile(t, "stderr")
		rep, o := Ps(QueryParams{Host: testHost, Version: "test", Transport: f.tr, Stderr: errf})
		if o != (Outcome{}) || rep == nil {
			t.Fatalf("outcome = %+v, report %v\n%s", o, rep, readAll(t, errf))
		}
		if rep.CPUs != runtime.NumCPU() || rep.NowUnixMs == 0 {
			t.Errorf("cpus %d, now %d; want %d and a host clock", rep.CPUs, rep.NowUnixMs, runtime.NumCPU())
		}
		if len(rep.Copies) != 1 {
			t.Fatalf("copies = %+v, want the root only", rep.Copies)
		}
		if c := rep.Copies[0]; c.Root != f.root || c.Held || c.Missing || c.UsedUnixMs == 0 {
			t.Errorf("copy = %+v, want %s idle and present", c, f.root)
		}
	})

	cases := []struct {
		name string
		tr   *scriptTransport
		want string
	}{
		{"unreachable", &scriptTransport{stderr: connRefused, code: sshLost}, connRefused},
		{"no report", &scriptTransport{stdout: frames(t, frame(proto.TypeExit, `{}`)), hold: true}, "ps: no report from host"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errf := tempFile(t, "stderr")
			rep, o := Ps(QueryParams{Host: testHost, Version: "test", Transport: tc.tr, Stderr: errf})
			got := readAll(t, errf)
			if rep != nil || o != (Outcome{Code: ExitFailure}) {
				t.Fatalf("report %v, outcome %+v\n%s", rep, o, got)
			}
			if want := linePrefix + testHost + ": " + tc.want; lastLine(got) != want {
				t.Fatalf("last line = %q, want %q", lastLine(got), want)
			}
		})
	}
}
