package posthog

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	posthogsdk "github.com/posthog/posthog-go/v2"

	"github.com/liverty-music/backend/internal/usecase"
)

// answers passes what the SDK reports about each event to the caller waiting
// for that event. Events nobody waits for are ignored.
type answers struct {
	mu      sync.Mutex
	waiting map[string]chan error
}

var _ posthogsdk.Callback = (*answers)(nil)

func newAnswers() *answers { return &answers{waiting: map[string]chan error{}} }

// expect registers a caller for the event uuid. done ends the wait. ok is false
// while another caller waits for the same event.
func (a *answers) expect(uuid string) (answer <-chan error, done func(), ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, taken := a.waiting[uuid]; taken {
		return nil, nil, false
	}
	ch := make(chan error, 1)
	a.waiting[uuid] = ch
	return ch, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.waiting, uuid)
	}, true
}

// Success implements posthogsdk.Callback: PostHog accepted the event.
func (a *answers) Success(msg posthogsdk.APIMessage) { a.deliver(msg, nil) }

// Failure implements posthogsdk.Callback: the SDK gave the event up.
func (a *answers) Failure(msg posthogsdk.APIMessage, err error) { a.deliver(msg, err) }

func (a *answers) deliver(msg posthogsdk.APIMessage, err error) {
	event, ok := msg.(posthogsdk.CaptureInApi)
	if !ok {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if ch, ok := a.waiting[event.Uuid]; ok {
		select {
		case ch <- err:
		default:
		}
	}
}

// retryableStatuses are the HTTP statuses after which the SDK, too, sends the
// same request again.
var retryableStatuses = []int{
	http.StatusNotFound, http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
	http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout,
}

// answerError maps what the SDK reported to nil (accepted), Unavailable (the
// same send can succeed later) or Internal (PostHog or the SDK refused the
// event, and would again).
func answerError(name usecase.AnalyticsEventName, err error) error {
	if err == nil {
		return nil
	}
	code := codes.Internal
	if event, ok := errors.AsType[*posthogsdk.CaptureEventError](err); ok && event.Exhausted {
		code = codes.Unavailable
	}
	if request, ok := errors.AsType[*posthogsdk.CaptureRequestError](err); ok &&
		// Without a status nothing answered; a 2xx here is an unreadable answer.
		(request.StatusCode < http.StatusMultipleChoices || slices.Contains(retryableStatuses, request.StatusCode)) {
		code = codes.Unavailable
	}
	if errors.Is(err, posthogsdk.ErrTooManyRequests) {
		code = codes.Unavailable
	}
	return apperr.Wrap(err, code, fmt.Sprintf("posthog did not accept %s", name))
}
