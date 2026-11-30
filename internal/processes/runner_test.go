package processes

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCaptureUsesChildPathAndKeepsStreamsSeparate(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, "bin", "emit"), `#!/bin/sh
printf '%s\r\n%s\r%s' "$0" "$1" "$TEST_VALUE"
printf 'diagnostic\r\n' >&2
exit 7
`)
	command := Command{Args: []string{"emit", "$(false);*"}, Dir: dir,
		Env: []string{"PATH=bin", "TEST_VALUE=from child"}}
	got, err := (Local{}).Capture(t.Context(), command, true)
	if err != nil || got != (Result{7, "bin/emit\n$(false);*\nfrom child", "diagnostic\n"}) {
		t.Fatalf("capture = %+v, %v", got, err)
	}
	_, err = (Local{}).Capture(t.Context(), command, false)
	var commandErr *CommandError
	if !errors.As(err, &commandErr) || commandErr.ExitCode != 7 || strings.Contains(err.Error(), "diagnostic") {
		t.Fatalf("unexpected command error: %v", err)
	}
}

func TestExecuteLogsAndInput(t *testing.T) {
	dir := t.TempDir()
	stdout := filepath.Join(dir, "out.log")
	stderr := filepath.Join(dir, "err.log")
	text := "данные\r\n"
	command := Command{Args: []string{"/bin/sh", "-c", "cat; printf 'stderr\r\n' >&2; exit 6"}, Dir: dir}
	code, err := (Local{}).Execute(t.Context(), command, Logs{Stdout: stdout, Stderr: stderr, Input: &text, Timeout: time.Second})
	if err != nil || code != 6 {
		t.Fatalf("execute = %d, %v", code, err)
	}
	assertFile(t, stdout, text)
	assertFile(t, stderr, "stderr\r\n")
	code, err = (Local{}).Execute(t.Context(), command, Logs{Stdout: stdout, Timeout: time.Second})
	if err != nil || code != 6 {
		t.Fatalf("execute = %d, %v", code, err)
	}
	assertFile(t, stdout, "stderr\r\n")
}

func TestCancelKillsDescendantAfterLeaderExits(t *testing.T) {
	dir := t.TempDir()
	// The leader exits on TERM. Only escalation to the group can stop the
	// descendant, whose heartbeat gives a check independent of the leader.
	fixture := filepath.Join(dir, "fixture")
	writeFixture(t, fixture, `#!/bin/sh
trap 'exit 0' TERM
echo "$$" > leader
(
	trap '' TERM
	echo ready > ready
	i=0
	while [ "$i" -lt 200 ]; do
		echo . >> heartbeat
		sleep 0.05
		i=$((i+1))
	done
) &
wait
`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (Local{}).Execute(ctx, Command{Args: []string{fixture}, Dir: dir},
			Logs{Stdout: filepath.Join(dir, "log")})
		done <- err
	}()
	waitForFile(t, filepath.Join(dir, "ready"))
	pidData, err := os.ReadFile(filepath.Join(dir, "leader"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid fixture PID %q", pidData)
	}
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	waitForFile(t, filepath.Join(dir, "heartbeat"))
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("execute returned %v", err)
		}
	case <-time.After(terminationGrace + 3*time.Second):
		t.Fatal("cancellation did not finish")
	}
	heartbeat := filepath.Join(dir, "heartbeat")
	// Allow the final signal to take effect before sampling the heartbeat.
	time.Sleep(50 * time.Millisecond)
	before, err := os.ReadFile(heartbeat)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	assertFile(t, heartbeat, string(before))
}

func TestExecuteReturnsSignalExitCode(t *testing.T) {
	code, err := (Local{}).Execute(t.Context(), Command{Args: []string{"/bin/sh", "-c", "kill -TERM $$"}},
		Logs{Stdout: filepath.Join(t.TempDir(), "log")})
	if err != nil || code != -int(syscall.SIGTERM) {
		t.Fatalf("execute = %d, %v", code, err)
	}
}

func writeFixture(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0700); err != nil {
		t.Fatal(err)
	}
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("%s = %q, %v; want %q", path, got, err, want)
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s did not appear", path)
}
