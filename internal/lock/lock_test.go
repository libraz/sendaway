package lock

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const (
	envHelperPath   = "LOCK_TEST_HELPER_PATH"
	helperHolder    = `{"run":"child"}`
	helperReadyLine = "held"
)

// TestMain doubles as the child process that holds the lock.
func TestMain(m *testing.M) {
	if p := os.Getenv(envHelperPath); p != "" {
		l, err := Acquire(context.Background(), p, []byte(helperHolder), nil)
		if err != nil {
			os.Exit(2)
		}
		_, _ = os.Stdout.WriteString(helperReadyLine + "\n")
		// Hold until the parent closes stdin or kills us.
		_, _ = os.Stdin.Read(make([]byte, 1))
		_ = l.Release()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestLockExcludesOtherProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")

	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), envHelperPath+"="+path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	// A held stdin pipe keeps the child alive; /dev/null would EOF at once.
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != helperReadyLine+"\n" {
		t.Fatalf("child not ready: %q, %v", line, err)
	}

	waited := make(chan []byte, 1)
	done := make(chan *Lock, 1)
	go func() {
		l, err := Acquire(context.Background(), path, []byte("parent"), func(cur []byte) { waited <- cur })
		if err != nil {
			t.Error(err)
		}
		done <- l
	}()

	select {
	case cur := <-waited:
		if string(cur) != helperHolder {
			t.Fatalf("holder seen = %q, want %q", cur, helperHolder)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("onWait not called")
	}
	select {
	case <-done:
		t.Fatal("acquired while child holds the lock")
	case <-time.After(200 * time.Millisecond):
	}

	_ = cmd.Process.Kill()
	_ = cmd.Wait()

	var l *Lock
	select {
	case l = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("not acquired after child died")
	}
	if l == nil {
		t.FailNow()
	}
	defer func() { _ = l.Release() }()
	if b, _ := os.ReadFile(path); string(b) != "parent" {
		t.Fatalf("file = %q, want parent", b)
	}
}

func TestHolderInfo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.lock")

	first, err := Acquire(context.Background(), path, []byte("a-much-longer-holder-record"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// A second acquirer sees the holder bytes, and ctx cancellation returns promptly.
	var seen []byte
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := Acquire(ctx, path, []byte("b"), func(cur []byte) { seen = cur }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("cancellation not prompt")
	}
	if string(seen) != "a-much-longer-holder-record" {
		t.Fatalf("seen = %q", seen)
	}

	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	// A shorter record fully replaces the longer one.
	second, err := Acquire(context.Background(), path, []byte("b"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Release() }()
	if b, _ := os.ReadFile(path); string(b) != "b" {
		t.Fatalf("file = %q, want b", b)
	}
}

func TestTryAcquire(t *testing.T) {
	path := filepath.Join(t.TempDir(), "try.lock")

	first, ok, err := TryAcquire(path, []byte("first"))
	if err != nil || !ok || first == nil {
		t.Fatalf("free lock: %v, %v, %v", first, ok, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "first" {
		t.Fatalf("file = %q, want first", b)
	}

	l, ok, err := TryAcquire(path, []byte("second"))
	if err != nil || ok || l != nil {
		t.Fatalf("held lock: %v, %v, %v", l, ok, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "first" {
		t.Fatalf("a refused attempt rewrote the holder: %q", b)
	}

	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	second, ok, err := TryAcquire(path, []byte("2"))
	if err != nil || !ok {
		t.Fatalf("released lock: %v, %v", ok, err)
	}
	defer func() { _ = second.Release() }()
	if b, _ := os.ReadFile(path); string(b) != "2" {
		t.Fatalf("file = %q, want 2", b)
	}

	if _, _, err := TryAcquire(filepath.Join(t.TempDir(), "no", "dir.lock"), nil); err == nil {
		t.Fatal("expected an error for a missing directory")
	}
}

func TestProbe(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "none.lock")
		held, holder, err := Probe(path)
		if err != nil || held || holder != nil {
			t.Fatalf("Probe = %v, %q, %v", held, holder, err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("probe created the file: %v", err)
		}
	})

	t.Run("free keeps holder", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "x.lock")
		l, err := Acquire(context.Background(), path, []byte("old-holder"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.Release(); err != nil {
			t.Fatal(err)
		}
		held, _, err := Probe(path)
		if err != nil || held {
			t.Fatalf("Probe = %v, %v; want free", held, err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != "old-holder" {
			t.Fatalf("holder = %q, %v; want unchanged", got, err)
		}
	})

	t.Run("held exclusively", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "x.lock")
		l, err := Acquire(context.Background(), path, []byte("me"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Release() }()
		held, holder, err := Probe(path)
		if err != nil || !held || string(holder) != "me" {
			t.Fatalf("Probe = %v, %q, %v; want held by me", held, holder, err)
		}
		got, _ := os.ReadFile(path)
		if string(got) != "me" {
			t.Fatalf("holder = %q; want unchanged", got)
		}
	})

	t.Run("concurrent probes see free", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "x.lock")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// A shared lock held by one probe-like fd must not make another probe busy.
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
			t.Fatal(err)
		}
		held, _, err := Probe(path)
		if err != nil || held {
			t.Fatalf("Probe = %v, %v; want free beside a shared lock", held, err)
		}
	})
}

func TestAcquireRetriesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	first, err := Acquire(context.Background(), path, []byte("a"), nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(pollInterval / 5)
		_ = first.Release()
	}()
	waited := false
	l, err := Acquire(context.Background(), path, []byte("b"), func([]byte) { waited = true })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Release() }()
	if waited {
		t.Fatal("onWait called although the holder released within pollInterval")
	}
}
