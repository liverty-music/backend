package jobrun_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/liverty-music/backend/cmd/job/internal/jobrun"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const helperEnv = "JOBRUN_TEST_HELPER"

// TestMain runs a job through Main instead of the tests when helperEnv names
// one, so a test can stop a real process and read its exit code.
func TestMain(m *testing.M) {
	mode := os.Getenv(helperEnv)
	if mode == "" {
		os.Exit(m.Run())
	}
	logger, err := logging.New()
	if err != nil {
		panic(err)
	}
	jobrun.Main(logger, "helper", func(ctx context.Context, _ *logging.Logger) error {
		switch mode {
		case "finishes":
			return nil
		case "fails":
			return errors.New("broken")
		case "gives-up":
			return jobrun.Unfinished(ctx, true)
		}
		// Works until it is asked to stop, like a loop over many items.
		fmt.Println("working")
		select {
		case <-ctx.Done():
		case <-time.After(30 * time.Second):
		}
		return jobrun.Unfinished(ctx, false)
	})
}

func TestMainExitCode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		mode     string
		stop     bool
		wantCode int
		wantLogs string
		noLogs   string
	}{
		// @spec components/infrastructure/backend/process/failure-alerts "Run that finishes its work"
		{name: "finished run succeeds", mode: "finishes", wantCode: 0, noLogs: "level=ERROR"},
		// @spec components/infrastructure/backend/process/failure-alerts "Run that fails"
		{name: "failed run fails the Job", mode: "fails", wantCode: 1, wantLogs: `level=ERROR msg="helper job failed"`},
		// @spec components/infrastructure/backend/process/failure-alerts "Run that gives up"
		{name: "run that gave up fails the Job", mode: "gives-up", wantCode: 1, wantLogs: jobrun.ErrCircuitBroken.Error()},
		// @spec components/infrastructure/backend/process/failure-alerts "Run asked to stop before it finished"
		{name: "stopped run fails the Job without an ERROR", mode: "works", stop: true, wantCode: 1, wantLogs: `level=WARN msg="job interrupted by signal"`, noLogs: "level=ERROR"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			cmd := exec.CommandContext(t.Context(), os.Args[0])
			cmd.Env = append(os.Environ(), helperEnv+"="+tt.mode)
			cmd.Stderr = &stderr
			stdout, err := cmd.StdoutPipe()
			require.NoError(t, err)
			require.NoError(t, cmd.Start())
			if tt.stop {
				line := make([]byte, len("working\n"))
				_, err := stdout.Read(line)
				require.NoError(t, err)
				require.NoError(t, cmd.Process.Signal(os.Interrupt))
			}
			rest, err := io.ReadAll(stdout)
			require.NoError(t, err)
			_ = cmd.Wait() // the exit code is checked below
			out := string(rest) + stderr.String()

			assert.Equal(t, tt.wantCode, cmd.ProcessState.ExitCode(), out)
			assert.Contains(t, out, tt.wantLogs)
			if tt.noLogs != "" {
				assert.NotContains(t, out, tt.noLogs)
			}
		})
	}
}

func TestUnfinished(t *testing.T) {
	t.Parallel()
	stopped, cancel := context.WithCancelCause(context.Background())
	errStop := errors.New("terminated signal received")
	cancel(errStop)

	require.NoError(t, jobrun.Unfinished(context.Background(), false))
	require.ErrorIs(t, jobrun.Unfinished(context.Background(), true), jobrun.ErrCircuitBroken)
	require.ErrorIs(t, jobrun.Unfinished(stopped, false), errStop)
}
