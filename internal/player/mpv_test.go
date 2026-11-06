package player

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// orphanParentEnv makes TestOrphanParentHelper act as the parent process of
// TestExecStarterChildDiesWithKilledParent: it reports its child's pid, then
// waits to be killed.
const orphanParentEnv = "GMUSIC_TEST_ORPHAN_PARENT"

func TestExecStarterChildDiesWithKilledParent(t *testing.T) {
	parent := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOrphanParentHelper$")
	parent.Env = append(os.Environ(), orphanParentEnv+"=1")
	stdout, err := parent.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, parent.Start())
	t.Cleanup(func() { _ = parent.Process.Kill() })

	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err, "helper never reported its child")
	child, err := strconv.Atoi(line[:len(line)-1])
	require.NoError(t, err)
	t.Cleanup(
		func() {
			if processRunning(child) {
				_ = syscall.Kill(child, syscall.SIGKILL)
			}
		},
	)
	require.True(t, processRunning(child), "child must run while its parent lives")

	require.NoError(t, parent.Process.Kill())
	_ = parent.Wait()

	assert.Eventually(
		t,
		func() bool { return !processRunning(child) },
		5*time.Second,
		10*time.Millisecond,
		"child outlived its SIGKILLed parent",
	)
}

func TestOrphanParentHelper(t *testing.T) {
	if os.Getenv(orphanParentEnv) == "" {
		t.Skip("helper process only")
	}
	proc, err := execStarter(context.Background(), "sleep", []string{"60"})
	require.NoError(t, err)
	fmt.Println(proc.(*execProcess).cmd.Process.Pid)
	time.Sleep(time.Minute)
}

func TestExecStarterChildSurvivesCallerThreadExit(t *testing.T) {
	// A goroutine exiting while locked takes its OS thread with it, which is
	// how the runtime retires a thread. If mpv was forked on that thread, its
	// parent-death signal would fire with the process still running.
	procs := make(chan mpvProcess, 1)
	errs := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		proc, err := execStarter(context.Background(), "sleep", []string{"60"})
		if err != nil {
			errs <- err
			return
		}
		procs <- proc
	}()

	var proc mpvProcess
	select {
	case proc = <-procs:
	case err := <-errs:
		require.NoError(t, err)
	}
	t.Cleanup(func() { _ = proc.Stop() })

	select {
	case <-proc.Done():
		require.Fail(t, "child died when the thread that called execStarter exited")
	case <-time.After(500 * time.Millisecond):
	}

	require.NoError(t, proc.Stop())
	select {
	case <-proc.Done():
	case <-time.After(5 * time.Second):
		require.Fail(t, "Stop did not end the child")
	}
}

func TestExecStarterContextCancelKillsChild(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proc, err := execStarter(ctx, "sleep", []string{"60"})
	require.NoError(t, err)

	cancel()
	select {
	case <-proc.Done():
	case <-time.After(5 * time.Second):
		require.Fail(t, "cancelling the context did not end the child")
	}
}

func TestExecStarterReportsStartFailure(t *testing.T) {
	notAProgram := filepath.Join(t.TempDir(), "not-a-program")
	require.NoError(t, os.WriteFile(notAProgram, []byte("\x00\x00"), 0o700))

	_, err := execStarter(context.Background(), notAProgram, nil)
	require.Error(t, err)
}

// processRunning treats a zombie as gone: an orphan's reaper may simply not
// have got to it yet.
func processRunning(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	// The state field follows the parenthesised command name.
	return !bytes.HasPrefix(bytes.TrimSpace(stat[bytes.LastIndexByte(stat, ')')+1:]), []byte("Z"))
}
