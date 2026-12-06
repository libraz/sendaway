package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/libraz/sendaway/internal/config"
)

func TestWhichPrintsNoNoteOnError(t *testing.T) {
	root := resolvedTemp(t)
	home := filepath.Join(root, "home")
	repo := filepath.Join(home, "proj")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, config.ProjectFile), []byte("remote: 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SENDAWAY_PASSTHROUGH", "")
	var out bytes.Buffer
	if err := which(&out, []string{"make"}, repo, &config.User{}, nil, home); err == nil {
		t.Fatal("want an error for an invalid project file")
	}
	if strings.Contains(out.String(), "stay local") {
		t.Errorf("closing note printed before an error:\n%s", out.String())
	}
}
