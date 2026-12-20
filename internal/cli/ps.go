package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/libraz/sendaway/internal/config"
	"github.com/libraz/sendaway/internal/proto"
	"github.com/libraz/sendaway/internal/remote"
	"github.com/libraz/sendaway/internal/run"
)

// psQuery asks host for its ps report. On failure it has already printed the
// reason to stderr.
type psQuery func(host string, stderr *os.File) (*proto.PsReport, run.Outcome)

// psMain is `sendaway ps` against the hosts of the user configuration.
func psMain(args []string, stdout io.Writer, stderr *os.File) int {
	if err := checkPsArgs(args); err != nil {
		return fail(stderr, err)
	}
	user, path, err := loadUser()
	if err != nil {
		return fail(stderr, err)
	}
	state, err := stateDir()
	if err != nil {
		return fail(stderr, err)
	}
	query := func(host string, stderr *os.File) (*proto.PsReport, run.Outcome) {
		return run.Ps(run.QueryParams{Host: host, Version: version(), Transport: newClient(user, host, state), Stderr: stderr})
	}
	return psCmd(args, stdout, stderr, user, path, query)
}

func checkPsArgs(args []string) error {
	if len(args) == 0 || len(args) == 1 && args[0] == "--all" {
		return nil
	}
	return usage("ps takes only --all")
}

// psCmd queries every host of user in parallel and prints the reports in
// configuration order. It returns 125 if any host failed.
func psCmd(args []string, stdout io.Writer, stderr *os.File, user *config.User, userPath string, query psQuery) int {
	if err := checkPsArgs(args); err != nil {
		return fail(stderr, err)
	}
	all := len(args) == 1
	hosts := hostsOf(user)
	if len(hosts) == 0 {
		return fail(stderr, errors.New("no host configured in "+userPath))
	}
	reports := make([]*proto.PsReport, len(hosts))
	outcomes := make([]run.Outcome, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Go(func() {
			reports[i], outcomes[i] = query(h, stderr)
		})
	}
	wg.Wait()

	code, printed := 0, false
	for i, h := range hosts {
		if outcomes[i].Signal != 0 {
			run.DieBySignal(outcomes[i].Signal)
		}
		if outcomes[i].Code != 0 || reports[i] == nil {
			code = run.ExitFailure
			continue
		}
		if printed {
			_, _ = fmt.Fprintln(stdout)
		}
		renderPs(stdout, h, reports[i], all)
		printed = true
	}
	return code
}

// renderPs prints one host's report: its CPU line, the running runs and, with
// all, the idle copies. Ages use the host's clock only.
func renderPs(w io.Writer, host string, rep *proto.PsReport, all bool) {
	_, _ = fmt.Fprintln(w, cpuLine(host, rep.CPUs, rep.Load))
	ago := func(ms int64) time.Duration { return time.Duration(max(rep.NowUnixMs-ms, 0)) * time.Millisecond }
	dash := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	running := 0
	for _, c := range rep.Copies {
		if !c.Held {
			continue
		}
		if running == 0 {
			_, _ = fmt.Fprintln(tw, "RUN\tELAPSED\tCOMMAND\tCOPY\tSTATUS")
		}
		running++
		elapsed := "-"
		if c.StartedUnixMs != 0 {
			elapsed = ago(c.StartedUnixMs).Round(time.Second).String()
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", dash(c.Run), elapsed, dash(c.Label), c.Root, dash(c.Status))
	}
	if running == 0 {
		_, _ = fmt.Fprintln(tw, "no runs")
	}
	_ = tw.Flush()
	if !all {
		return
	}

	idle := 0
	for _, c := range rep.Copies {
		if c.Held {
			continue
		}
		if idle == 0 {
			_, _ = fmt.Fprintln(tw, "idle copies:")
			_, _ = fmt.Fprintln(tw, "LAST USED\tCOPY")
		}
		idle++
		root := c.Root
		if c.Missing {
			root += " (missing)"
		}
		_, _ = fmt.Fprintf(tw, "%s ago\t%s\n", remote.FormatAge(ago(c.UsedUnixMs)), root)
	}
	if idle == 0 {
		_, _ = fmt.Fprintln(tw, "no idle copies")
	}
	_ = tw.Flush()
}
