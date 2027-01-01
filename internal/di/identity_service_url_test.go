package di_test

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/di"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setenvAll sets every variable in env for the test.
func setenvAll(t *testing.T, env map[string]string) {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
}

// Outside local the workflow worker and the admin console API reach the
// identity provider only through the identity service, so without its URL
// they refuse to start instead of starting without verification emails,
// passkey recovery links, fan deletion or Organizer provisioning.
func TestCallersRequireIdentityServiceURLOutsideLocal(t *testing.T) {
	base := map[string]string{
		"ENVIRONMENT":                       "production",
		"DATABASE_INSTANCE_CONNECTION_NAME": "project:region:instance",
		"DATABASE_NAME":                     "liverty-music",
		"DATABASE_USER":                     "backend-app@liverty-music-prod.iam",
		"TELEMETRY_OTLP_ENDPOINT":           "otel-collector:4318",
		"OIDC_ISSUER_URL":                   "https://auth.liverty-music.app",
		"GCP_GEMINI_SEARCH_API_KEY":         "gemini-key",
		"VAPID_PUBLIC_KEY":                  "vapid-pub",
		"VAPID_PRIVATE_KEY":                 "vapid-priv",
		"POSTMARK_REPLY_TO_ADDRESS":         "support@liverty-music.app",
		"EMAIL_VERIFICATION_CODE_KEY":       "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
	}

	t.Run("the workflow worker", func(t *testing.T) {
		setenvAll(t, base)
		setenvAll(t, map[string]string{
			"GCP_PROJECT_ID":                   "liverty-music-prod",
			"ANALYTICS_INTERNAL_EMAIL_DOMAINS": "team.example",
			"FANARTTV_API_KEY":                 "fanart-key",
			"POSTHOG_PROJECT_API_KEY":          "phc_x",
			"SERIES_IMAGE_SERVICE_URL":         "http://series-image-processor:9101",
			"STORAGE_BUCKET":                   "public",
			"STORAGE_INTERNAL_BUCKET":          "internal",
		})

		_, err := di.InitializeWorkerApp(context.Background())

		require.Error(t, err)
		assert.Contains(t, err.Error(), "required outside local but not set: IDENTITY_SERVICE_URL")
	})

	t.Run("the admin console API", func(t *testing.T) {
		setenvAll(t, base)
		setenvAll(t, map[string]string{
			"API_WORKLOAD":                                         "admin",
			"FAN_WEB_BASE_URL":                                     "https://liverty-music.app",
			"CORS_ALLOWED_ORIGINS":                                 "https://liverty-music.app",
			"ADMIN_CORS_ALLOWED_ORIGINS":                           "https://admin.liverty-music.app",
			"ORGANIZER_CORS_ALLOWED_ORIGINS":                       "https://organizer.liverty-music.app",
			"RECEPTION_CORS_ALLOWED_ORIGINS":                       "https://reception.liverty-music.app",
			"CDN_BASE_URL":                                         "https://cdn.liverty-music.app",
			"POCKET_SIGN_BASE_URL":                                 "https://verify.mock.p8n.app",
			"POCKET_SIGN_CALLBACK_URL":                             "https://api.liverty-music.app/pocket-sign/callback",
			"POCKET_SIGN_TENANT_ID":                                "tenant",
			"POCKET_SIGN_TOKEN":                                    "ps-token",
			"STORAGE_BUCKET":                                       "storage",
			"STORAGE_INTERNAL_BUCKET":                              "storage-internal",
			"STRIPE_FOLLOW_PLAN_ARENA_PRICE_ID":                    "price_arena",
			"STRIPE_FOLLOW_PLAN_BILLING_PORTAL_CONFIGURATION_ID":   "bpc_follow_plan",
			"STRIPE_FOLLOW_PLAN_HALL_PRICE_ID":                     "price_hall",
			"STRIPE_ONBOARDING_RETURN_URL":                         "https://organizer.liverty-music.app/",
			"STRIPE_SECRET_KEY":                                    "sk_test_x",
			"STRIPE_MODE":                                          "test",
			"STRIPE_WEBHOOK_SIGNING_SECRET":                        "whsec_x",
			"WEBHOOK_LOGIN_EVENT_SIGNING_KEY":                      "login-key",
			"ORGANIZER_CONSOLE_PROJECT_ID":                         "organizer-console-project",
			"ZITADEL_INTERNAL_URL":                                 "http://zitadel-api.zitadel.svc.cluster.local:80",
			"ZITADEL_ADMIN_CONSOLE_PROJECT_ID":                     "admin-console-project",
			"ZITADEL_INTROSPECTION_KEY_FOR_ADMIN_CONSOLE_API_PATH": "/secrets/admin-console-api.json",
		})

		_, err := di.InitializeApp(context.Background())

		require.Error(t, err)
		assert.Contains(t, err.Error(), "required outside local but not set: IDENTITY_SERVICE_URL")
		assert.NotContains(t, err.Error(), "ZITADEL", "every other setting is given")
	})
}
