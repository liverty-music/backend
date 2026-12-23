package di_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
)

// eventSubjects reads the subjects of every event from the constants that
// define them, so an event added without a receiver fails the test.
func eventSubjects(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../entity/event_data.go", nil, 0)
	require.NoError(t, err)
	var subjects []string
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || !strings.HasPrefix(spec.Names[0].Name, "Subject") || len(spec.Values) != 1 {
			return true
		}
		value, err := strconv.Unquote(spec.Values[0].(*ast.BasicLit).Value)
		require.NoError(t, err)
		subjects = append(subjects, value)
		return true
	})
	slices.Sort(subjects)
	return subjects
}

func TestReceivers_CoverEveryEvent(t *testing.T) {
	t.Parallel()
	receivers, behaviors := di.ReceiverTables()

	bySubject, byName := map[string]bool{}, map[string][]string{}
	for _, r := range receivers {
		assert.NotContains(t, byName, r.Name, "a name is one receiver's")
		byName[r.Name] = r.Subjects
		assert.NotNil(t, r.Receive, r.Name)
		for _, s := range r.Subjects {
			bySubject[s] = true
		}
	}
	assert.Equal(t, eventSubjects(t), slices.Sorted(maps.Keys(bySubject)))
	assert.Len(t, bySubject, 32)
	assert.Len(t, receivers, 40)

	// The same reactions to the same events as the consumers they replace: the
	// event consumer's, and the image consumer's one.
	delete(behaviors, "log-poison")
	behaviors["process-series-image"] = []string{entity.SubjectSeriesImageUploaded}
	assert.Equal(t, behaviors, byName)
}

// A receiver that calls a service with a limit waits on that service's queue,
// where it holds up no other receiver.
func TestReceivers_Queues(t *testing.T) {
	t.Parallel()
	receivers, _ := di.ReceiverTables()
	own := map[string]string{
		"refresh-artist":                    usecase.ArtistLookupQueue,
		"resolve-artist-image":              usecase.ArtistLookupQueue,
		"discover-ticket-sales-on-tracking": usecase.TicketSaleSearchQueue,
		"process-series-image":              usecase.SeriesImageQueue,
	}
	for _, r := range receivers {
		want, ok := own[r.Name]
		if !ok && strings.HasPrefix(r.Name, "track-") {
			want, ok = usecase.AnalyticsQueue, true
		}
		if !ok {
			want = usecase.DeliveryQueue
		}
		assert.Equal(t, want, r.Queue, r.Name)
	}
}
