package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const catalog = "# Analytics Event Catalogue\n" +
	"\n" +
	"| `not.in.the.table` | before the heading |\n" +
	"\n" +
	"## Event catalogue\n" +
	"\n" +
	"| Event name | Repository |\n" +
	"| --- | --- |\n" +
	"| `user.created` | backend |\n" +
	"| `$ai_generation` | backend |\n" +
	"| `app.shared` | frontend |\n" +
	"\n" +
	"### Removed events\n" +
	"\n" +
	"| Event name | Reason |\n" +
	"| --- | --- |\n" +
	"| `user.deleted` | never emitted |\n"

// eventsGo writes a Go file declaring the constants and returns its path.
func eventsGo(t *testing.T, constants string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "analytics_events.go")
	src := "package usecase\n\ntype AnalyticsEventName string\n\nconst (\n" + constants + ")\n"
	require.NoError(t, os.WriteFile(path, []byte(src), 0o600))
	return path
}

func serve(t *testing.T, status int, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/event-catalog.md"
}

func TestRun(t *testing.T) {
	t.Parallel()

	const (
		userCreated = "\tEventUserCreated AnalyticsEventName = \"user.created\"\n"
		aiGen       = "\tEventAIGeneration AnalyticsEventName = \"$ai_generation\"\n"
	)

	tests := []struct {
		name      string
		constants string
		catalog   string
		// wantErr are texts the error names; none means the check passes.
		wantErr []string
	}{
		{
			name:      "pass when every constant is listed, though the catalogue lists more",
			constants: userCreated + aiGen,
			catalog:   catalog,
		},
		{
			name:      "fail naming a constant the catalogue does not list",
			constants: userCreated + "\tEventNew AnalyticsEventName = \"user.renamed\"\n",
			catalog:   catalog,
			wantErr:   []string{"EventNew", "user.renamed"},
		},
		{
			name:      "fail on a constant listed only under Removed events",
			constants: "\tEventUserDeleted AnalyticsEventName = \"user.deleted\"\n",
			catalog:   catalog,
			wantErr:   []string{"user.deleted"},
		},
		{
			name:      "fail on a name found only before the table",
			constants: "\tEventOther AnalyticsEventName = \"not.in.the.table\"\n",
			catalog:   catalog,
			wantErr:   []string{"not.in.the.table"},
		},
		{
			name:      "fail on a constant whose name cannot be read",
			constants: userCreated + "\tEventAlias = EventUserCreated\n",
			catalog:   catalog,
			wantErr:   []string{"EventAlias is not a string literal"},
		},
		{
			name:      "fail when the table cannot be found",
			constants: userCreated,
			catalog:   "## Event catalog\n| `user.created` | backend |\n",
			wantErr:   []string{"Event catalogue"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := run(context.Background(), serve(t, http.StatusOK, tt.catalog), eventsGo(t, tt.constants), time.Millisecond)

			if len(tt.wantErr) == 0 {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			for _, want := range tt.wantErr {
				assert.ErrorContains(t, err, want)
			}
		})
	}

	t.Run("fail naming the URL when the catalogue cannot be fetched", func(t *testing.T) {
		t.Parallel()
		url := serve(t, http.StatusNotFound, "not found")

		err := run(context.Background(), url, eventsGo(t, userCreated), time.Millisecond)

		assert.ErrorContains(t, err, url)
		assert.ErrorContains(t, err, "404")
	})

	t.Run("read a catalogue file", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "event-catalog.md")
		require.NoError(t, os.WriteFile(path, []byte(catalog), 0o600))

		assert.NoError(t, run(context.Background(), path, eventsGo(t, userCreated), time.Millisecond))
	})
}

func TestRun_FetchRetry(t *testing.T) {
	t.Parallel()

	// dropped stands for a connection closed before any response.
	const dropped = 0

	tests := []struct {
		name string
		// answers are the server's responses in order; the last one repeats.
		answers   []int
		wantCalls int32
		wantErr   string
	}{
		{name: "try again after HTTP 503", answers: []int{503, 200}, wantCalls: 2},
		{name: "try again after HTTP 500", answers: []int{500, 200}, wantCalls: 2},
		{name: "try again after HTTP 429", answers: []int{429, 200}, wantCalls: 2},
		{name: "try again after a network error", answers: []int{dropped, 200}, wantCalls: 2},
		{name: "fail with the last error after the last try", answers: []int{500, 500, 503}, wantCalls: 3, wantErr: "503"},
		{name: "fail at once on HTTP 404", answers: []int{404, 200}, wantCalls: 1, wantErr: "404"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				status := tt.answers[min(int(calls.Add(1)), len(tt.answers))-1]
				if status == dropped {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(catalog))
			}))
			t.Cleanup(srv.Close)

			err := run(context.Background(), srv.URL, eventsGo(t, "\tEventUserCreated AnalyticsEventName = \"user.created\"\n"), time.Millisecond)

			assert.Equal(t, tt.wantCalls, calls.Load())
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
