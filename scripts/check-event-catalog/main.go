// Command check-event-catalog fails when the backend defines an analytics
// event that the event catalogue does not list.
//
// It compares the constants of internal/usecase/analytics_events.go with the
// "Event catalogue" table of docs/analytics/event-catalog.md on the
// specification repository's main branch. It checks this direction only: a
// catalogue entry merges before the code that emits the event, so a listed
// event without a constant is expected.
//
// Run it from the repository root (`make check-event-catalog`). -catalog reads
// another copy of the catalogue, a URL or a file path.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v7"
	"github.com/liverty-music/backend/pkg/httpx"
)

const (
	catalogURL = "https://raw.githubusercontent.com/liverty-music/specification/main/docs/analytics/event-catalog.md"
	eventsFile = "internal/usecase/analytics_events.go"

	// The table of the events the catalogue lists runs from tableHeading to
	// removedHeading; the table after it lists the events that were removed.
	tableHeading   = "## Event catalogue"
	removedHeading = "### Removed events"

	// One failed response from the host must not fail CI. fetchTimeout limits
	// each try, and the wait doubles after each one.
	fetchTries     = 3
	fetchTimeout   = 30 * time.Second
	fetchFirstWait = 2 * time.Second
)

// eventCell matches a table row whose first cell is a backticked event name.
var eventCell = regexp.MustCompile("^\\|\\s*`([^`]+)`\\s*\\|")

func main() {
	catalog := flag.String("catalog", catalogURL, "URL or file path of the event catalogue")
	flag.Parse()

	if err := run(context.Background(), *catalog, eventsFile, fetchFirstWait); err != nil {
		fmt.Fprintln(os.Stderr, "check-event-catalog:", err)
		os.Exit(1)
	}
}

// run checks the constants of the Go file at eventsPath against the catalogue
// at catalog. firstWait is the wait before a failed fetch is tried again.
func run(ctx context.Context, catalog, eventsPath string, firstWait time.Duration) error {
	source, err := os.ReadFile(eventsPath)
	if err != nil {
		return fmt.Errorf("read the event constants: %w", err)
	}
	events, err := constants(eventsPath, source)
	if err != nil {
		return err
	}
	markdown, err := read(ctx, catalog, firstWait)
	if err != nil {
		return fmt.Errorf("read the event catalogue from %s: %w", catalog, err)
	}
	listed, err := listedEvents(string(markdown))
	if err != nil {
		return fmt.Errorf("read the event catalogue from %s: %w", catalog, err)
	}

	var missing []string
	for _, e := range events {
		if !listed[e.name] {
			missing = append(missing, fmt.Sprintf("  %s (%q)", e.constant, e.name))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%d event(s) of %s are not in the %q table of %s:\n%s\nadd each to the catalogue and merge it in the specification repository first",
			len(missing), eventsPath, tableHeading, catalog, strings.Join(missing, "\n"))
	}
	fmt.Printf("check-event-catalog: all %d events of %s are in %s\n", len(events), eventsPath, catalog)
	return nil
}

// event is one event constant: its Go name and the event name it holds.
type event struct {
	constant string
	name     string
}

// constants returns every constant declared in the Go source. Each must be a
// string literal, so that none escapes the check unread.
func constants(path string, source []byte) ([]event, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse the event constants: %w", err)
	}
	var events []event
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			declared, err := specEvents(spec.(*ast.ValueSpec))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			events = append(events, declared...)
		}
	}
	if len(events) == 0 {
		return nil, fmt.Errorf("%s declares no event constant", path)
	}
	return events, nil
}

// specEvents returns the constants of one line of a const declaration.
func specEvents(value *ast.ValueSpec) ([]event, error) {
	events := make([]event, 0, len(value.Names))
	for i, ident := range value.Names {
		var literal *ast.BasicLit
		if i < len(value.Values) {
			literal, _ = value.Values[i].(*ast.BasicLit)
		}
		if literal == nil || literal.Kind != token.STRING {
			return nil, fmt.Errorf("constant %s is not a string literal", ident.Name)
		}
		name, err := strconv.Unquote(literal.Value)
		if err != nil {
			return nil, fmt.Errorf("constant %s: %w", ident.Name, err)
		}
		events = append(events, event{constant: ident.Name, name: name})
	}
	return events, nil
}

// read returns the content at source, an http(s) URL or a file path. A fetch
// that fails for a reason that can pass is tried again.
func read(ctx context.Context, source string, firstWait time.Duration) ([]byte, error) {
	if !strings.HasPrefix(source, "https://") && !strings.HasPrefix(source, "http://") {
		return os.ReadFile(source)
	}
	waits := backoff.NewExponentialBackOff()
	waits.InitialInterval = firstWait
	waits.Multiplier = 2
	return backoff.Retry(ctx, func() ([]byte, error) { return fetch(ctx, source) },
		backoff.WithBackOff(waits),
		backoff.WithMaxTries(fetchTries),
		backoff.WithMaxElapsedTime(0), // fetchTries and fetchTimeout are the limits.
		backoff.WithNotify(func(err error, wait time.Duration) {
			fmt.Fprintf(os.Stderr, "check-event-catalog: %v; trying again in %s\n", err, wait.Round(time.Millisecond))
		}),
	)
}

// fetch reads url once. Its error is permanent when another try would get the
// same answer, such as a 404.
func fetch(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, backoff.Permanent(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("fetch failed: HTTP %s", resp.Status)
		if httpx.IsRetryableStatus(resp.StatusCode) || resp.StatusCode >= http.StatusInternalServerError {
			return nil, err
		}
		return nil, backoff.Permanent(err)
	}
	return io.ReadAll(resp.Body)
}

// listedEvents returns the event names of the catalogue's table. It fails when
// the table cannot be found, rather than reading the removed events as listed.
func listedEvents(markdown string) (map[string]bool, error) {
	listed := make(map[string]bool)
	inTable, ended := false, false
	for line := range strings.Lines(markdown) {
		line = strings.TrimSpace(line)
		switch {
		case line == tableHeading:
			inTable = true
		case inTable && line == removedHeading:
			inTable, ended = false, true
		case inTable:
			if m := eventCell.FindStringSubmatch(line); m != nil {
				listed[m[1]] = true
			}
		}
	}
	switch {
	case !ended:
		return nil, fmt.Errorf("no %q heading followed by a %q heading", tableHeading, removedHeading)
	case len(listed) == 0:
		return nil, errors.New("the event catalogue table lists no event")
	}
	return listed, nil
}
