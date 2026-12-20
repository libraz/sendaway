package run

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/libraz/sendaway/internal/export"
	"github.com/libraz/sendaway/internal/proto"
)

// QueryParams is what a host-wide query needs: no project, root or lock.
type QueryParams struct {
	// Host is the ssh alias shown in failure lines.
	Host string
	// Version is the local sendaway version, shown on a protocol mismatch.
	Version   string
	Transport Transport
	Stderr    *os.File
}

// Fetch brings the root-relative paths from the host's copy of the project into
// dest, applying the same checks as pull.
func Fetch(p Params, paths []string, dest string) Outcome {
	con := newConsole(p.Stderr, p.Stderr)
	in := watchInterrupts()
	defer in.stop()
	ex, o := call(p, con, in, &proto.Request{Op: proto.OpFetch, Pull: paths})
	if ex == nil {
		return o
	}
	if len(ex.Rejected) > 0 {
		con.line("pull refused: " + rejectedList(ex.Rejected))
		return Outcome{Code: ExitFailure}
	}
	if len(ex.Collect) == 0 {
		return Outcome{}
	}
	if err := p.Transport.Pull(in.ctx, p.remoteRoot(), ex.Collect, dest); err != nil {
		if sig := in.signal(); sig != 0 {
			return signalled(sig)
		}
		con.line("fetch failed: " + err.Error())
		return Outcome{Code: ExitFailure}
	}
	return Outcome{}
}

// Forget removes the host's copy of the project and its remote state, then
// the copy's local export under stateDir unless a run holds its local lock.
func Forget(p Params, stateDir string) Outcome {
	con := newConsole(p.Stderr, p.Stderr)
	in := watchInterrupts()
	defer in.stop()
	if ex, o := call(p, con, in, &proto.Request{Op: proto.OpForget}); ex == nil {
		return o
	}
	holder, _ := json.Marshal(localHolder{Argv: []string{"sendaway", "forget"}, StartedUnixMs: time.Now().UnixMilli()})
	removed, err := export.Remove(stateDir, p.remoteRoot(), holder)
	switch {
	case err != nil:
		con.line("remove export: " + err.Error())
	case !removed:
		con.line("local export in use; left in place: " + filepath.Join(stateDir, "exports", export.Key(p.remoteRoot())))
	}
	return Outcome{}
}

// Ps asks the host for its ps report. A failure is shown as one line naming
// the host, and never falls back to anything local.
func Ps(p QueryParams) (*proto.PsReport, Outcome) {
	con := newConsole(p.Stderr, p.Stderr)
	in := watchInterrupts()
	defer in.stop()
	failed := func(msg string) (*proto.PsReport, Outcome) {
		con.line(p.Host + ": " + msg)
		return nil, Outcome{Code: ExitFailure}
	}
	s, f := exchange(p.Transport, con, in, p.Version, &proto.Request{Protocol: proto.Protocol, Op: proto.OpPs})
	switch {
	case f == nil:
	case f.sig != 0:
		return nil, signalled(f.sig)
	case f.ph != nil:
		return failed(f.ph.summary())
	default:
		return failed(f.msg)
	}
	if len(s.info) == 0 {
		return failed("ps: no report from host")
	}
	var rep proto.PsReport
	if err := json.Unmarshal(s.info, &rep); err != nil {
		return failed("decode ps report: " + err.Error())
	}
	return &rep, Outcome{}
}

// signalled is the outcome of a run ended by sig.
func signalled(sig syscall.Signal) Outcome {
	return Outcome{Code: 128 + int(sig), Signal: sig}
}

// call runs a request that has no push phase and returns its exit frame, or
// nil and the outcome to end with.
func call(p Params, con *console, in *interrupts, req *proto.Request) (*proto.Exit, Outcome) {
	failed := func(msg string) (*proto.Exit, Outcome) {
		con.line(msg)
		return nil, Outcome{Code: ExitFailure}
	}
	req.Protocol = proto.Protocol
	req.Root = p.remoteRoot()
	req.Cwd = p.remoteRoot()
	if err := req.Validate(); err != nil {
		return failed(err.Error())
	}
	if err := checkRoot(p.Root); err != nil {
		return failed(err.Error())
	}
	s, f := exchange(p.Transport, con, in, p.Version, req)
	switch {
	case f == nil:
		return &s.exit, Outcome{}
	case f.sig != 0:
		return nil, signalled(f.sig)
	case f.ph != nil:
		f.ph.show(con)
		return nil, Outcome{Code: ExitFailure}
	}
	return failed(f.msg)
}

// callFailure is why an exchange produced no usable exit frame.
type callFailure struct {
	sig syscall.Signal // interrupted
	ph  *preHello      // the session never got past hello
	msg string         // the reason line otherwise
}

// exchange opens a session, sends req and waits for its exit frame. On
// success the session holds the exit and, for a query, the info body.
func exchange(tr Transport, con *console, in *interrupts, version string, req *proto.Request) (*session, *callFailure) {
	s, err := open(tr, con, req.Op)
	if err != nil {
		return nil, &callFailure{msg: err.Error()}
	}
	if ph := s.handshake(in, version); ph != nil {
		if ph.sig != 0 {
			return nil, &callFailure{sig: ph.sig}
		}
		return nil, &callFailure{ph: ph}
	}
	s.request(req)
	e, sig := s.await(in)
	if sig != 0 {
		return nil, &callFailure{sig: sig}
	}
	if msg := e.failure(true); msg != "" {
		return nil, &callFailure{msg: msg}
	}
	return s, nil
}
