package webhook_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lestrrat-go/jwx/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/adapter/webhook"
	"github.com/liverty-music/backend/internal/adapter/webhook/mocks"
	"github.com/pannpers/go-logging/logging"
)

func newLogger(t *testing.T) *logging.Logger {
	t.Helper()
	l, err := logging.New()
	require.NoError(t, err)
	return l
}

// tokenWith returns a parsed webhook token carrying the given private claims.
func tokenWith(t *testing.T, privateClaims map[string]any) jwt.Token {
	t.Helper()
	tok := jwt.New()
	for k, v := range privateClaims {
		require.NoError(t, tok.Set(k, v))
	}
	return tok
}

// appendClaims posts body to the handler and decodes the append_claims of a
// 200 response.
func appendClaims(t *testing.T, handler http.Handler, body string) []map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/pre-access-token", bytes.NewBufferString(body))
	handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp struct {
		AppendClaims []map[string]any `json:"append_claims"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp.AppendClaims
}

func TestPreAccessTokenHandler_Claims(t *testing.T) {
	t.Parallel()
	email := map[string]any{"key": "email", "value": "alice@example.com"}
	tests := []struct {
		name string
		user map[string]any
		want []map[string]any
	}{
		{
			// @spec components/adapter/fan/api/webhook/pre-access-token "Verified address"
			name: "verified address",
			user: map[string]any{"human": map[string]any{"email": "alice@example.com", "is_email_verified": true}},
			want: []map[string]any{email, {"key": "email_verified", "value": true}},
		},
		{
			// @spec components/adapter/fan/api/webhook/pre-access-token "Payload without the flag"
			name: "payload without the flag",
			user: map[string]any{"human": map[string]any{"email": "alice@example.com"}},
			want: []map[string]any{email, {"key": "email_verified", "value": false}},
		},
		{
			// @spec components/adapter/fan/api/webhook/pre-access-token "Machine user"
			name: "machine user, which has no human object",
			user: map[string]any{"id": "312909075212468632"},
			want: []map[string]any{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			validator := mocks.NewMockTokenValidator(t)
			validator.EXPECT().ValidateWebhookToken(mock.Anything, "signed-body").Return(tokenWith(t, map[string]any{"user": tt.user}), nil)
			handler := webhook.NewPreAccessTokenHandler(validator, newLogger(t))

			claims := appendClaims(t, handler, "signed-body")

			assert.Equal(t, tt.want, claims)
		})
	}
}

func TestPreAccessTokenHandler_InvalidToken_Returns401(t *testing.T) {
	t.Parallel()
	validator := mocks.NewMockTokenValidator(t)
	validator.EXPECT().ValidateWebhookToken(mock.Anything, "forged-body").Return(nil, errors.New("bad signature"))
	handler := webhook.NewPreAccessTokenHandler(validator, newLogger(t))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/pre-access-token", bytes.NewBufferString("forged-body"))
	handler.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestPreAccessTokenHandler_EmptyBody_Returns400(t *testing.T) {
	t.Parallel()
	handler := webhook.NewPreAccessTokenHandler(mocks.NewMockTokenValidator(t), newLogger(t))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/pre-access-token", bytes.NewBuffer(nil))
	handler.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestPreAccessTokenHandler_GET_ReturnsMethodNotAllowed(t *testing.T) {
	t.Parallel()
	handler := webhook.NewPreAccessTokenHandler(mocks.NewMockTokenValidator(t), newLogger(t))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/pre-access-token", nil)
	handler.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	assert.Equal(t, http.MethodPost, rec.Header().Get("Allow"))
}
