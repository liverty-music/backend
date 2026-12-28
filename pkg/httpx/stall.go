package httpx

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"
)

// ErrStalled is the failure of a request that [StallTransport] gave up because
// the server sent nothing for too long. It is neither context.Canceled nor
// context.DeadlineExceeded, so a caller does not take it for its own context's
// end.
var ErrStalled = errors.New("the server stopped sending")

// StallTransport wraps an http.RoundTripper and gives up a request whose server
// sends nothing for the timeout: no answer, or no next piece of the body. The
// request, or the read of the body, then fails with [ErrStalled].
//
// It is for a response that takes minutes, which an overall timeout would cut
// off however well it goes. The time the caller spends between two reads of the
// body does not count.
type StallTransport struct {
	base    http.RoundTripper
	timeout time.Duration
}

// NewStallTransport creates a StallTransport that wraps base.
//
// If base is nil, http.DefaultTransport is used.
func NewStallTransport(base http.RoundTripper, timeout time.Duration) *StallTransport {
	if base == nil {
		base = http.DefaultTransport
	}
	return &StallTransport{base: base, timeout: timeout}
}

// RoundTrip implements [http.RoundTripper].
func (st *StallTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(req.Context())
	timer := time.AfterFunc(st.timeout, func() { cancel(ErrStalled) })

	resp, err := st.base.RoundTrip(req.WithContext(ctx))
	timer.Stop()
	if err != nil {
		err = stalledOr(ctx, err)
		cancel(nil)
		return nil, err
	}
	resp.Body = &stallBody{ReadCloser: resp.Body, ctx: ctx, cancel: cancel, timer: timer, timeout: st.timeout}
	return resp, nil
}

// stalledOr returns ErrStalled when that is why the request's context ended,
// otherwise err.
func stalledOr(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), ErrStalled) {
		return ErrStalled
	}
	return err
}

// stallBody is a response body of which one read may wait only for the timeout.
type stallBody struct {
	io.ReadCloser
	ctx     context.Context
	cancel  context.CancelCauseFunc
	timer   *time.Timer
	timeout time.Duration
}

// Read implements [io.Reader].
func (b *stallBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.timeout)
	n, err := b.ReadCloser.Read(p)
	b.timer.Stop()
	if err != nil && !errors.Is(err, io.EOF) {
		err = stalledOr(b.ctx, err)
	}
	return n, err
}

// Close implements [io.Closer] and ends the request.
func (b *stallBody) Close() error {
	b.timer.Stop()
	err := b.ReadCloser.Close()
	b.cancel(nil)
	return err
}
