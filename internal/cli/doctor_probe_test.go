package cli

import (
	"os/exec"
	"strings"
	"testing"
)

func TestShimProbeScriptQuotesNames(t *testing.T) {
	script := shimProbeScript([]string{"no-such-tool-x", "a;echo injected"})
	out, err := exec.Command("sh", "-c", script).Output()
	if err != nil {
		t.Fatal(err)
	}
	for l := range strings.Lines(string(out)) {
		if strings.TrimSpace(l) == "injected" {
			t.Fatalf("a shim name ran as shell code:\n%s", out)
		}
	}
	if !strings.Contains(string(out), "a;echo injected: not found") {
		t.Errorf("name not probed as one word:\n%s", out)
	}
}
