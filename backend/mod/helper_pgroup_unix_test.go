//go:build unix

package mod

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A timed-out command must take its whole process TREE with it. WaitDelay alone
// only unblocks Run(): os/exec's default Cancel kills the /bin/sh and leaves
// backgrounded grandchildren running, so a persistently hanging external ingest
// leaks one process tree per feed per cycle on the serve loop. The grandchild
// here writes its own pid, closes the inherited stdout (so only the GROUP kill —
// not WaitDelay's pipe force-close — can account for its death), then sleeps
// well past the deadline; afterwards signal 0 must find no such process.
func TestRunSubprocessKillsProcessGroup(t *testing.T) {
	orig := subprocessWaitDelay
	subprocessWaitDelay = 200 * time.Millisecond
	defer func() { subprocessWaitDelay = orig }()

	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	_, err := RunSubprocess(ctx,
		"sh -c 'echo $$ > "+pidFile+"; exec sleep 30' >/dev/null 2>&1 & wait", nil, "", nil)
	if err == nil {
		t.Fatal("RunSubprocess returned nil error; want the timeout error")
	}

	data, rerr := os.ReadFile(pidFile)
	if rerr != nil {
		t.Fatalf("grandchild never wrote its pid: %v", rerr)
	}
	pid, perr := strconv.Atoi(strings.TrimSpace(string(data)))
	if perr != nil {
		t.Fatalf("bad pid %q: %v", data, perr)
	}
	// The group kill is asynchronous with our return; give it a moment to land.
	for range 50 {
		if err := syscall.Kill(pid, 0); err != nil {
			return // gone (ESRCH) — the kill reached the grandchild
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL) // never leak it out of the test
	t.Fatalf("grandchild %d survived the cancelled command", pid)
}

// assertGroupGone fails the test if the background pid recorded in pidFile is
// still alive, killing it so it never outlives the test. Signal 0 on a pid
// reaped by init (the orphaned grandchild) reports ESRCH once the kill lands.
func assertGroupGone(t *testing.T, pidFile string) {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("background child never wrote its pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("bad pid %q: %v", data, err)
	}
	for range 50 {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("background child %d outlived the call", pid)
}

// An exit-0 command whose background child keeps only stderr (stdout sent
// elsewhere, as `helper >/dev/null &` or `nohup x >log &` leaves it) returns at
// once with its output. The child gets an *os.File stderr whose read end drr
// copies on its own goroutine, so Wait never waits on that pipe, and the group
// kill after Run takes the child, which ends the copy (D106 × D105).
func TestRunSubprocessBackgroundChildOnStderrDoesNotStall(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	start := time.Now()
	out, err := RunSubprocess(context.Background(),
		"sleep 8 >/dev/null & echo $! > "+pidFile+"; echo ok", nil, "", nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("RunSubprocess: %v", err)
	}
	if string(out) != "ok" {
		t.Errorf("stdout = %q, want %q", out, "ok")
	}
	if elapsed >= 2*time.Second {
		t.Errorf("RunSubprocess took %v; want < 2s (a stderr-only background child held the call)", elapsed)
	}
	assertGroupGone(t, pidFile)
}

// A child that leaves the group (setsid) is out of the kill's reach and may keep
// stderr open for as long as it likes: the copy is joined for subprocessWaitDelay
// at most, and the call still returns the command's output, not an error.
func TestRunSubprocessStderrOfAnEscapedChildIsBounded(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("no setsid on PATH")
	}
	orig := subprocessWaitDelay
	subprocessWaitDelay = 200 * time.Millisecond
	defer func() { subprocessWaitDelay = orig }()

	// The child writes its pid only once setsid has moved it, and the leader
	// waits for that, so the group kill cannot catch it before it escapes.
	pidFile := filepath.Join(t.TempDir(), "pid")
	start := time.Now()
	out, err := RunSubprocess(context.Background(),
		"setsid sh -c 'echo $$ > "+pidFile+"; exec sleep 8' >/dev/null & "+
			"while [ ! -s "+pidFile+" ]; do sleep 0.01; done; echo ok", nil, "", nil)
	elapsed := time.Since(start)
	defer killPidFile(t, pidFile)
	if elapsed < subprocessWaitDelay {
		t.Errorf("RunSubprocess took %v; the escaped child should have held the copy for %v", elapsed, subprocessWaitDelay)
	}
	if err != nil {
		t.Fatalf("RunSubprocess: %v", err)
	}
	if string(out) != "ok" {
		t.Errorf("stdout = %q, want %q", out, "ok")
	}
	if elapsed >= 2*time.Second {
		t.Errorf("RunSubprocess took %v; want < 2s", elapsed)
	}
}

// killPidFile SIGKILLs the pid recorded in pidFile, if any: a child the group
// kill cannot reach must not outlive the test.
func killPidFile(t *testing.T, pidFile string) {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}
