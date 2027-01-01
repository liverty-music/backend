// Package config provides application configuration management using environment variables.
// It uses github.com/kelseyhightower/envconfig for loading configuration from environment variables
// with support for validation, default values, and environment-specific helpers.
//
// # Workload-Specific Configuration
//
// Each backend workload loads only the environment variables it needs:
//
//	// API server — loads all fields including JWT and VAPID
//	cfg, err := config.Load[config.ServerConfig]()
//
//	// CronJob — loads base fields plus GCP and PostHog
//	cfg, err := config.Load[config.JobConfig]()
//
//	// Workflow worker — loads base fields plus the settings of its workflows
//	cfg, err := config.Load[config.WorkerConfig]()
//
//	// Identity service — no database; the identity-provider keys
//	cfg, err := config.Load[config.IdentityConfig]()
//
// # BaseConfig
//
// All workload configs embed BaseConfig which provides:
//   - ENVIRONMENT: Environment (local, development, staging, production)
//   - SHUTDOWN_TIMEOUT: Graceful shutdown timeout (default: 30s)
//   - DATABASE_*: Database connection settings
//   - LOGGING_*: Log level and format
//   - TELEMETRY_*: OpenTelemetry tracing
//
// # Validation
//
// Each config type implements Validate() with workload-appropriate checks.
// Outside ENVIRONMENT=local, every setting a workload depends on is required:
// a missing one stops the process at startup with the variable's name, instead
// of starting with the feature silently switched off (a no-op adapter, a stub,
// or an empty bucket name that only fails on the first call). Only local
// development may leave them empty.
//
//	if err := cfg.Validate(); err != nil {
//		log.Fatalf("Invalid configuration: %v", err)
//	}
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/kelseyhightower/envconfig"
)

// BaseConfig contains fields shared by all backend workloads.
type BaseConfig struct {
	// Environment is one of local, development, staging or production.
	// Required with no default: a missing value used to mean "local", which
	// skips every check that only applies outside local development.
	Environment string `envconfig:"ENVIRONMENT" required:"true"`

	// Shutdown timeout
	ShutdownTimeout time.Duration `envconfig:"SHUTDOWN_TIMEOUT" default:"30s"`

	// Logging configuration
	Logging LoggingConfig `envconfig:""`

	// Database configuration
	Database DatabaseConfig `envconfig:""`

	// Telemetry configuration
	Telemetry TelemetryConfig `envconfig:""`

	// GoroutineLeak configures the goroutine leak detection, which every
	// long-running process runs and no job does.
	GoroutineLeak GoroutineLeakConfig `envconfig:""`
}

// WorkerConfig is the configuration of the workflow worker (cmd/worker). It
// reads the fan workload's ConfigMap and Secrets, so it runs as the same
// database identity as the code its workflows take over.
type WorkerConfig struct {
	BaseConfig

	// EmailVerification holds the key of the email verification codes.
	EmailVerification EmailVerificationConfig `envconfig:""`

	// VAPID signs the Web Push messages of the deliver-notification workflow.
	VAPID VAPIDConfig `envconfig:""`

	// AccountEmailConfig sends the emails of the user workflows: the
	// verification emails, the passkey recovery links and the passkey change
	// emails.
	AccountEmailConfig

	// GCP holds the project whose Google Maps Places API the
	// create-from-discovered workflow resolves venues with, and the Gemini
	// settings of the concert searcher the search-concerts workflow calls.
	GCP GCPConfig `envconfig:""`

	// PostHog receives the pipeline signals of the concert searches and of
	// each create-from-discovered batch, the usage of each Gemini call, and the
	// announced events of product analytics. Required outside local.
	PostHog PostHogConfig `envconfig:""`

	// AnalyticsInternalEmailDomains are the email domains of the Users that are
	// ours: team members and automated tests. Product analytics leaves out what
	// they do. Comma-separated, without spaces. Required outside local.
	AnalyticsInternalEmailDomains []string `envconfig:"ANALYTICS_INTERNAL_EMAIL_DOMAINS"`

	// FanartTVAPIKey authenticates the lookups of a new artist's images.
	// Required outside local.
	FanartTVAPIKey string `envconfig:"FANARTTV_API_KEY"`

	// SeriesImageServiceURL is the address of the series image process, which
	// decodes the images organizers upload. Required outside local.
	SeriesImageServiceURL string `envconfig:"SERIES_IMAGE_SERVICE_URL"`

	// StorageInternalBucket holds the originals organizers upload, and
	// StorageBucket the variants fans are served. Required outside local; a local
	// worker processes no series image.
	StorageInternalBucket string `envconfig:"STORAGE_INTERNAL_BUCKET"`
	StorageBucket         string `envconfig:"STORAGE_BUCKET"`

	// StripeSecretKey authenticates the captures and releases of the issue
	// and release-card-authorization workflows. Required outside local; a
	// local worker without it uses the noop card authorizations, whose calls
	// fail with Unavailable and are tried again until the deadline.
	StripeSecretKey string `envconfig:"STRIPE_SECRET_KEY"`

	// StripeMode is the Stripe mode this environment declares, test or live.
	// Required outside local; StripeSecretKey must be a key of that mode.
	StripeMode string `envconfig:"STRIPE_MODE"`

	// StripeFollowPlan names the Stripe objects of the paid follow plans, which
	// the change-follow-plan and sync-follow-plan workflows read and charge.
	// Required whenever StripeSecretKey is set.
	StripeFollowPlan StripeFollowPlanConfig `envconfig:""`

	// SettlementDisputeBufferDays is the minimum number of calendar days that
	// must elapse after the event's start_time before the release-due-settlements
	// schedule releases funds to the Organizer. This dispute-safety buffer
	// ensures the platform retains the funds long enough to respond to
	// chargebacks. The gate condition is load-bearing for the 収納代行
	// characterisation (the gate matters, not a bright-line duration). Default
	// 7 days.
	SettlementDisputeBufferDays int `envconfig:"STRIPE_SETTLEMENT_DISPUTE_BUFFER_DAYS" default:"7"`

	// FirstFollowSearchLimit is how many artists may have been searched in the
	// last 24 hours for the first follow of an artist still to start a search.
	FirstFollowSearchLimit int `envconfig:"LIMIT_SEARCHES_BEFORE_FOLLOW_WAITS" default:"70"`
}

// Validate checks the worker configuration: the base and GCP settings, and
// outside local the VAPID keys, the settings of the receivers
// (fanart.tv, PostHog and the internal email domains, the series image process
// and its two buckets), the identity service, the
// issuer, the GCP project, the Gemini key, the Stripe secret key, and the
// emails' Reply-To address and mail service token, without which no
// verification email is sent. With a Stripe secret key it needs the follow plan
// settings. The Stripe secret key must be of the mode
// STRIPE_MODE declares.
func (c *WorkerConfig) Validate() error {
	if err := c.BaseConfig.Validate(); err != nil {
		return err
	}
	if err := c.GCP.Validate(); err != nil {
		return err
	}
	if err := validateStripeMode(c.StripeSecretKey, c.StripeMode, c.IsLocal()); err != nil {
		return err
	}
	if err := c.StripeFollowPlan.Validate(c.StripeSecretKey); err != nil {
		return err
	}
	if _, err := c.EmailVerification.Key(); err != nil {
		return err
	}
	if err := validateEmailDomains("ANALYTICS_INTERNAL_EMAIL_DOMAINS", c.AnalyticsInternalEmailDomains); err != nil {
		return err
	}
	if c.IsLocal() {
		return nil
	}
	return requireSet(
		envVar{"ANALYTICS_INTERNAL_EMAIL_DOMAINS", strings.Join(c.AnalyticsInternalEmailDomains, ",")},
		envVar{"EMAIL_VERIFICATION_CODE_KEY", c.EmailVerification.CodeKey},
		envVar{"FANARTTV_API_KEY", c.FanartTVAPIKey},
		envVar{"GCP_GEMINI_SEARCH_API_KEY", c.GCP.GeminiSearchAPIKey},
		envVar{"GCP_PROJECT_ID", c.GCP.ProjectID},
		envVar{"POSTHOG_PROJECT_API_KEY", c.PostHog.ProjectAPIKey},
		envVar{"SERIES_IMAGE_SERVICE_URL", c.SeriesImageServiceURL},
		envVar{"STORAGE_BUCKET", c.StorageBucket},
		envVar{"STORAGE_INTERNAL_BUCKET", c.StorageInternalBucket},
		envVar{"IDENTITY_SERVICE_URL", c.IdentityServiceURL},
		envVar{"OIDC_ISSUER_URL", c.ZitadelDomain},
		envVar{"POSTMARK_REPLY_TO_ADDRESS", c.Postmark.ReplyToAddress},
		envVar{"POSTMARK_SERVER_TOKEN", c.Postmark.ServerToken},
		envVar{"VAPID_PRIVATE_KEY", c.VAPID.PrivateKey},
		envVar{"VAPID_PUBLIC_KEY", c.VAPID.PublicKey},
		envVar{"STRIPE_SECRET_KEY", c.StripeSecretKey},
	)
}

// ServerConfig is the configuration for the API server workload.
type ServerConfig struct {
	BaseConfig

	// EmailVerification holds the key of the email verification codes.
	EmailVerification EmailVerificationConfig `envconfig:""`

	// Limits holds the limits on what one caller can set off through the API.
	Limits APILimitsConfig `envconfig:""`

	// Workload names the API deployment this process runs as: fan, admin,
	// organizer or reception. Every deployment runs the same binary, so this,
	// not the presence of a credential, decides the listeners it serves and the
	// work only one deployment may do: Organization provisioning for
	// Organizers (with its reconciler) runs on admin.
	// Required outside local; local runs as every workload at once.
	Workload string `envconfig:"API_WORKLOAD"`

	// Server settings (port, host, timeouts, CORS)
	Server ServerSettings `envconfig:""`

	// Webhook settings: the dedicated listener for Zitadel Actions v2 and
	// Stripe webhooks, on a separate port from the public Connect-RPC server.
	Webhook WebhookSettings `envconfig:""`

	// JWT configuration
	JWT JWTConfig `envconfig:""`

	// GCP configuration
	GCP GCPConfig `envconfig:""`

	// VAPID configuration for Web Push notifications
	VAPID VAPIDConfig `envconfig:""`

	// IdentityServiceURL is the identity service's listener for the admin
	// workload (h2c, http://identity:9101), for Organization provisioning. No
	// other API workload calls the identity service, and none holds an
	// identity-provider credential. Required outside local on the admin
	// workload.
	IdentityServiceURL string `envconfig:"IDENTITY_SERVICE_URL"`

	// FanClientID is the fan app's client id at the sign-in service: the
	// audience of the ID token that proves a fan's fresh sign-in before the
	// fan deletes their account. Required outside local on the fan workload.
	FanClientID string `envconfig:"FAN_OIDC_CLIENT_ID"`

	// OrganizerConsoleProjectID is the Zitadel `organizer-console` project id,
	// Project-Granted to each Organizer's Organization and used as the role
	// container (the `owner` role) when creating the owner identity. It is
	// also the audience the organizer API requires in a token. Required
	// outside local on the admin and organizer workloads.
	OrganizerConsoleProjectID string `envconfig:"ORGANIZER_CONSOLE_PROJECT_ID"`

	// SignInCheck is what the fan, admin console and organizer API servers
	// check a sign-in token with.
	SignInCheck SignInCheckConfig `envconfig:""`

	// StorageInternalBucket is the GCS bucket that holds raw originals
	// uploaded by organizers (write-only for the API, read by the workflow
	// worker). Signed PUT URLs point here.
	StorageInternalBucket string `envconfig:"STORAGE_INTERNAL_BUCKET"`

	// StorageBucket is the CDN-served GCS bucket that holds the
	// processed thumb/large WebP variants. The admin Organizer deletion removes
	// a deleted Organizer's variants from it.
	StorageBucket string `envconfig:"STORAGE_BUCKET"`

	// CDNBaseURL is the public CDN base URL used to compose served
	// series-image variant URLs (thumb/large). Injected into
	// the object storage SeriesImageURLBuilder at DI wiring time. Required outside local; empty in
	// local development disables cover-image URLs on organizer-facing
	// ConcertService responses rather than emitting a malformed relative URL.
	CDNBaseURL string `envconfig:"CDN_BASE_URL"`

	// FanWebBaseURL is the fan web origin (scheme and host only, e.g.
	// "https://liverty-music.app") used for the canonical og:url and the
	// default og:image of a concert page's link preview. Required with no
	// default: a wrong origin would publish links to another environment in
	// every shared preview, so a missing value must stop the server.
	FanWebBaseURL string `envconfig:"FAN_WEB_BASE_URL" required:"true"`

	// PocketSign holds the Pocket Sign Stamp API credentials. Required outside
	// local. In local development, leaving all four fields empty selects the
	// StubVerifier, which returns UNAVAILABLE on every identity verification
	// call.
	PocketSign PocketSignConfig `envconfig:""`

	// Stripe holds configuration for the Stripe payment provider.
	// The secret key value is provisioned externally via GCP Secret Manager /
	// ESO (ExternalSecretOperator) and injected as the STRIPE_SECRET_KEY
	// environment variable. Stripe KYC and live-mode key activation are
	// prerequisites handled outside this codebase; see the cloud-provisioning
	// repo for the ESO/Secret Manager resource definitions. Required outside
	// local. In local development an empty StripeSecretKey selects a no-op
	// payment adapter that returns Unavailable, so it starts without a Stripe
	// account.
	Stripe StripeConfig `envconfig:""`
}

// APILimitsConfig holds how much the calls of the API may set off. Each number
// is configurable per environment.
type APILimitsConfig struct {
	// VerificationEmailsPerAddress is how many verification emails one address
	// is asked for in any 60 minutes.
	VerificationEmailsPerAddress int `envconfig:"LIMIT_VERIFICATION_EMAILS_PER_ADDRESS_HOUR" default:"3"`
	// VerificationEmailsPerUser is how many one User asks for in any 10 minutes.
	VerificationEmailsPerUser int `envconfig:"LIMIT_VERIFICATION_EMAILS_PER_USER_10M" default:"3"`
	// VerificationEmailsPerUserDay is how many one User asks for in any 24 hours.
	VerificationEmailsPerUserDay int `envconfig:"LIMIT_VERIFICATION_EMAILS_PER_USER_DAY" default:"10"`
	// NewArtistsPerHour is how many artists may be registered in 60 minutes
	// before name search and similar artists register no more.
	NewArtistsPerHour int `envconfig:"LIMIT_NEW_ARTISTS_PER_HOUR" default:"1500"`
	// PushSubscriptionsPerUser is how many PushSubscriptions one User keeps.
	PushSubscriptionsPerUser int `envconfig:"LIMIT_PUSH_SUBSCRIPTIONS_PER_USER" default:"10"`
}

// JobConfig is the configuration for batch job workloads (e.g., concert-discovery CronJob).
type JobConfig struct {
	BaseConfig

	// GCP configuration
	GCP GCPConfig `envconfig:""`

	// FanartTV API Key for artist image sync job
	FanartTVAPIKey string `envconfig:"FANARTTV_API_KEY"`

	// PostHog configuration for the pipeline signals of the
	// sales-phase-discovery job (search outcomes and external model usage).
	// Optional: with no project API key the jobs report nothing.
	PostHog PostHogConfig `envconfig:""`

	// DailyConcertSearchLimit is how many searches one daily run of the
	// concert-discovery job starts.
	DailyConcertSearchLimit int `envconfig:"LIMIT_DAILY_CONCERT_SEARCHES" default:"40"`
}

// AccountEmailConfig is what a workload needs to email a fan about their
// account: the issuer the fan web origin of the links derives from, the
// identity service that issues passkey registration links and changes
// identities, and Postmark.
type AccountEmailConfig struct {
	// ZitadelDomain is the Zitadel instance URL for API calls.
	// Same value as OIDC_ISSUER_URL used by the API server.
	ZitadelDomain string `envconfig:"OIDC_ISSUER_URL"`

	// IdentityServiceURL is the identity service's listener for the other
	// backend workloads (e.g. http://identity:9100, h2c). Passkey
	// registration links, sign-in name changes and identity removals go
	// through it; the caller holds no identity-provider credential. Required
	// outside local; unset in local development, no passkey registration link
	// can be sent.
	IdentityServiceURL string `envconfig:"IDENTITY_SERVICE_URL"`

	// Postmark sends the emails. When its server token is empty a no-op
	// sender is used that fails with Unavailable.
	Postmark PostmarkConfig `envconfig:""`
}

// EmailVerificationConfig holds the secret key the 6-digit codes of
// EmailVerifications follow from. The fan API compares codes with it and the
// workflow worker emails them, so both hold the same key.
type EmailVerificationConfig struct {
	// CodeKey is the standard base64 encoding of 32 random bytes. Required
	// outside local on the fan workload and the workflow worker.
	CodeKey string `envconfig:"EMAIL_VERIFICATION_CODE_KEY"`
}

// emailVerificationCodeKeyLen is the length of the decoded key.
const emailVerificationCodeKeyLen = 32

// Key decodes CodeKey; nil when it is unset (local development).
func (c EmailVerificationConfig) Key() ([]byte, error) {
	if c.CodeKey == "" {
		return nil, nil
	}
	key, err := base64.StdEncoding.DecodeString(c.CodeKey)
	if err != nil {
		// The decoder's error quotes its position, never the key.
		return nil, fmt.Errorf("invalid EMAIL_VERIFICATION_CODE_KEY: %w", err)
	}
	if len(key) != emailVerificationCodeKeyLen {
		return nil, fmt.Errorf("invalid EMAIL_VERIFICATION_CODE_KEY: it must encode %d bytes, not %d", emailVerificationCodeKeyLen, len(key))
	}
	return key, nil
}

// PostmarkConfig holds the Postmark transactional email settings. The server
// API token is the one Zitadel's SMTP already uses; it is sourced from GCP
// Secret Manager via ESO and injected as POSTMARK_SERVER_TOKEN.
type PostmarkConfig struct {
	// ServerToken is the Postmark Server API token. Empty in local
	// development to disable email.
	ServerToken string `envconfig:"POSTMARK_SERVER_TOKEN"`
	// FromAddress is the sender address, on the domain verified in Postmark
	// (noreply@mail.liverty-music.app in prod, mail.dev in dev).
	FromAddress string `envconfig:"POSTMARK_FROM_ADDRESS" default:"Liverty Music <noreply@mail.liverty-music.app>"`
	// ReplyToAddress is the Reply-To of every email: the support address
	// (support@liverty-music.app), since the sender address receives no mail.
	// Required outside local, with no default; empty in local development sends
	// no Reply-To.
	ReplyToAddress string `envconfig:"POSTMARK_REPLY_TO_ADDRESS"`
	// MessageStream is the Postmark message stream; "outbound" is the
	// default transactional stream.
	MessageStream string `envconfig:"POSTMARK_MESSAGE_STREAM" default:"outbound"`
}

// ServerSettings represents HTTP server settings (port, host, timeouts, CORS).
type ServerSettings struct {
	// Port to listen on
	Port int `envconfig:"SERVER_PORT" default:"8080"`

	// Host to bind to
	Host string `envconfig:"SERVER_HOST" default:"localhost"`

	// ReadHeaderTimeout bounds reading a request's headers.
	ReadHeaderTimeout time.Duration `envconfig:"SERVER_READ_HEADER_TIMEOUT" default:"5s"`

	// ReadTimeout bounds reading a whole request. The load balancer passes the
	// body on as the caller's network delivers it, so this is as long as
	// HandlerTimeout: the server never gives up on a body before it would give
	// up on the call, and still gives up on one that never finishes.
	ReadTimeout time.Duration `envconfig:"SERVER_READ_TIMEOUT" default:"30s"`

	// Handler timeout is the default safety net for all RPCs.
	// Individual RPC deadlines are controlled by client-side timeoutMs.
	HandlerTimeout time.Duration `envconfig:"SERVER_HANDLER_TIMEOUT" default:"30s"`

	// IdleTimeout bounds how long an idle connection is kept. The load balancer
	// keeps its connections for 600s, which cannot be configured, so this is
	// longer: a server that closes first can close a connection the load
	// balancer is about to use, and the caller receives 502.
	// https://docs.cloud.google.com/load-balancing/docs/https/request-distribution
	IdleTimeout time.Duration `envconfig:"SERVER_IDLE_TIMEOUT" default:"620s"`

	// Allowed CORS origins
	AllowedOrigins []string `envconfig:"CORS_ALLOWED_ORIGINS"`

	// AdminPort is the port for the dedicated admin Connect server (admin-scoped
	// RPCs only). It runs as a second listener in the same backend binary on its
	// own ingress host, governed independently of the fan API.
	AdminPort int `envconfig:"ADMIN_SERVER_PORT" default:"8090"`

	// AdminAllowedOrigins is the CORS allowlist for the admin server (admin
	// origins only), configured independently of AllowedOrigins.
	AdminAllowedOrigins []string `envconfig:"ADMIN_CORS_ALLOWED_ORIGINS"`

	// OrganizerPort is the port for the dedicated organizer Connect server
	// (organizer-facing OrganizerService only). It runs as a third listener in
	// the same backend binary on its own ingress host
	// (api.organizer.{base-domain}), governed independently of the fan and
	// admin servers.
	OrganizerPort int `envconfig:"ORGANIZER_SERVER_PORT" default:"8091"`

	// OrganizerAllowedOrigins is the CORS allowlist for the organizer server
	// (organizer-console origins only), configured independently of other
	// servers' CORS lists.
	OrganizerAllowedOrigins []string `envconfig:"ORGANIZER_CORS_ALLOWED_ORIGINS"`

	// ReceptionPort is the port for the dedicated reception Connect server
	// (the unauthenticated ReceptionService a venue staff device calls). It
	// runs as a fourth listener in the same backend binary, exposed only by the
	// reception-api workload on its own ingress host
	// (api.reception.{base-domain}).
	ReceptionPort int `envconfig:"RECEPTION_SERVER_PORT" default:"8092"`

	// ReceptionAllowedOrigins is the CORS allowlist for the reception server
	// (the reception web origin only), configured independently of other
	// servers' CORS lists.
	ReceptionAllowedOrigins []string `envconfig:"RECEPTION_CORS_ALLOWED_ORIGINS"`

	// Rate limiting configuration
	RateLimit RateLimitConfig `envconfig:""`

	// MaxRequestBytes is the largest request message the server reads, after any
	// compression is undone; 0 keeps connect's default of 4 MiB. It limits the
	// fan API: the servers of the other workloads set it to 0.
	MaxRequestBytes int `envconfig:"LIMIT_FAN_API_REQUEST_BYTES" default:"262144"`
}

// RateLimitConfig holds rate limiting parameters for the API server.
type RateLimitConfig struct {
	// AuthRPS is the sustained request rate for authenticated users (per second).
	AuthRPS float64 `envconfig:"RATE_LIMIT_AUTH_RPS" default:"10"`
	// AuthBurst is the maximum burst size for authenticated users.
	AuthBurst int `envconfig:"RATE_LIMIT_AUTH_BURST" default:"100"`
	// AnonRPS is the sustained request rate for unauthenticated clients (per second).
	AnonRPS float64 `envconfig:"RATE_LIMIT_ANON_RPS" default:"30"`
	// AnonBurst is the maximum burst size for unauthenticated clients.
	AnonBurst int `envconfig:"RATE_LIMIT_ANON_BURST" default:"60"`
}

// DatabaseConfig represents database-specific configuration.
type DatabaseConfig struct {
	// Database host
	Host string `envconfig:"DATABASE_HOST" default:"localhost"`

	// Database port
	Port int `envconfig:"DATABASE_PORT" default:"5432"`

	// Database name
	Name string `envconfig:"DATABASE_NAME" required:"true"`

	// Database user
	User string `envconfig:"DATABASE_USER" required:"true"`

	// Database SSL mode
	SSLMode string `envconfig:"DATABASE_SSL_MODE" default:"disable"`

	// Database schema (sets search_path in DSN)
	Schema string `envconfig:"DATABASE_SCHEMA" default:"app"`

	// Maximum number of open connections to the database.
	// Default 10 is conservative enough for multi-pod deployments against
	// small instances (e.g., Cloud SQL db-f1-micro with max_connections=25).
	// Override per environment via DATABASE_MAX_OPEN_CONNS.
	MaxOpenConns int `envconfig:"DATABASE_MAX_OPEN_CONNS" default:"10"`

	// Minimum number of idle connections maintained in the pool.
	// Keeps a small warm pool to avoid connection setup latency on first queries
	// after idle periods. Maps to pgxpool MinConns.
	MaxIdleConns int `envconfig:"DATABASE_MAX_IDLE_CONNS" default:"2"`

	// Maximum lifetime of a connection in seconds before it is closed and replaced.
	// Set to 30 minutes (1800s) to ensure periodic recycling for server-side resource
	// hygiene and graceful handling of Cloud SQL maintenance events.
	// Note: With Cloud SQL IAM auth, the connector auto-refreshes tokens for new
	// connections, so this does not need to be shorter than the 60-minute token lifetime.
	ConnMaxLifetime int `envconfig:"DATABASE_CONN_MAX_LIFETIME" default:"1800"`

	// Maximum time in seconds a connection can be idle before it is closed.
	// Connections beyond MinConns are released after this duration, freeing DB
	// connection slots for other workloads. Set to 10 minutes (600s) to balance
	// slot efficiency with avoiding excessive reconnection churn.
	MaxConnIdleTime int `envconfig:"DATABASE_MAX_CONN_IDLE_TIME" default:"600"`

	// Interval in seconds between health checks on idle connections.
	// Detects and removes stale connections caused by Cloud SQL restarts or
	// network interruptions. Matches pgxpool default of 1 minute.
	HealthCheckPeriod int `envconfig:"DATABASE_HEALTH_CHECK_PERIOD" default:"60"`

	// Instance Connection Name (e.g., project:region:instance)
	// Required for Cloud SQL Connector (non-local environments)
	InstanceConnectionName string `envconfig:"DATABASE_INSTANCE_CONNECTION_NAME"`
}

// LoggingConfig represents logging-specific configuration.
type LoggingConfig struct {
	// Log level (debug, info, warn, error)
	Level string `envconfig:"LOGGING_LEVEL" default:"info"`

	// Log format (json, text)
	Format string `envconfig:"LOGGING_FORMAT" default:"json"`

	// Enable structured logging
	Structured bool `envconfig:"LOGGING_STRUCTURED" default:"true"`

	// Include caller information
	IncludeCaller bool `envconfig:"LOGGING_INCLUDE_CALLER" default:"false"`
}

// TelemetryConfig represents telemetry-specific configuration.
type TelemetryConfig struct {
	// OTLP exporter endpoint for sending traces
	OTLPEndpoint string `envconfig:"TELEMETRY_OTLP_ENDPOINT"`

	// Service name for tracing
	ServiceName string `envconfig:"TELEMETRY_SERVICE_NAME" default:"go-backend-scaffold"`

	// Service version for tracing
	ServiceVersion string `envconfig:"TELEMETRY_SERVICE_VERSION" default:"1.0.0"`

	// SamplerRatio controls the trace sampling rate (0.0 to 1.0).
	// Uses ParentBased(TraceIDRatioBased) sampler. Default 1.0 samples all traces.
	SamplerRatio float64 `envconfig:"TELEMETRY_SAMPLER_RATIO" default:"1.0"`
}

// GCPConfig represents Google Cloud specific configuration.
type GCPConfig struct {
	// GCP Project ID
	ProjectID string `envconfig:"GCP_PROJECT_ID"`

	// GCP Location (e.g., us-central1)
	Location string `envconfig:"GCP_LOCATION" default:"us-central1"`

	// Model override for the Gemini searchers' grounded call (GoogleSearch +
	// URLContext). Set per job; unset falls back to the searcher's built-in
	// default: gemini-4-hydrogen for both the concert searcher
	// (ConcertSearchModel) and the published-sale searcher
	// (PublishedSaleSearchModel).
	GeminiSearchModelExtract string `envconfig:"GCP_GEMINI_SEARCH_MODEL_EXTRACT"`

	// Thinking level for the concert searcher (Gemini 3 series). Empty leaves the SDK/model
	// default in place. Accepted: "", "low", "medium", "high".
	GeminiSearchThinkingLevel string `envconfig:"GCP_GEMINI_SEARCH_THINKING_LEVEL"`

	// Thinking level override for the searchers' grounded call. Unset falls
	// back to GeminiSearchThinkingLevel, then to the searcher's default "low"
	// (ConcertSearchThinkingLevel, PublishedSaleSearchThinking).
	// Accepted: "", "low", "medium", "high".
	GeminiSearchThinkingExtract string `envconfig:"GCP_GEMINI_SEARCH_THINKING_EXTRACT"`

	// API key for the Gemini API direct backend (BackendGeminiAPI).
	// REQUIRED outside local on the workflow worker, which runs the concert
	// searcher, and by the ticket sale discovery job — Vertex AI does not support
	// URLContext or GoogleSearch.TimeRangeFilter, which the two-step
	// grounded-extract pipeline depends on. Get a key at
	// https://aistudio.google.com/apikey and apply API restrictions
	// (Generative Language API only) before 2026-06-19.
	GeminiSearchAPIKey string `envconfig:"GCP_GEMINI_SEARCH_API_KEY"`

	// Service tier of the concert searcher's requests (Gemini API
	// service_tier): "flex" costs half per token, may answer up to 15 minutes
	// later and refuses requests while busy; "standard" sends no tier. Setting
	// it to "standard" leaves the flex tier without a release.
	GeminiConcertSearchServiceTier string `envconfig:"GCP_GEMINI_CONCERT_SEARCH_SERVICE_TIER" default:"flex"`

	// Freshness window for the concert-search cache. A completed search within
	// this window suppresses a repeat external call. Empty/zero falls back
	// to defaultSearchCacheTTL via SearchCacheTTL(); prod sets 96h.
	GeminiSearchCacheTTL time.Duration `envconfig:"GCP_GEMINI_SEARCH_CACHE_TTL"`

	// Skip window after a successful discovery. If a new concert was found
	// for an artist within this window, the external search is skipped
	// (announcements are batch-then-quiet, so re-searching just re-finds the
	// same events). Empty/zero falls back to defaultSearchDiscoveryWindow.
	GeminiSearchDiscoveryWindow time.Duration `envconfig:"GCP_GEMINI_SEARCH_DISCOVERY_WINDOW"`

	// An artist whose last find is longer ago than GeminiSearchQuietAfter, or
	// that was never found, is quiet: its completed search stays fresh for
	// GeminiSearchQuietTTL instead of the cache TTL. Empty/zero fall back to
	// defaultSearchQuietAfter and defaultSearchQuietTTL.
	GeminiSearchQuietAfter time.Duration `envconfig:"GCP_GEMINI_SEARCH_QUIET_AFTER"`
	GeminiSearchQuietTTL   time.Duration `envconfig:"GCP_GEMINI_SEARCH_QUIET_TTL"`

	// Look-ahead window for the sales-reminders scan. TicketSales whose
	// start falls within [now, now+window] are included in the
	// reminder evaluation pass. Zero falls back to
	// defaultSalesReminderWindow (7 days).
	SalesReminderWindow time.Duration `envconfig:"GCP_SALES_REMINDER_WINDOW"`
}

// Defaults for the concert searcher's single grounded call. Thinking "medium"
// produced timeouts and empty responses (tune-concert-search-grounding).
// gemini-4-hydrogen replaced gemini-3.8-flash in
// pass-tour-detail-pages-to-concert-search: on the A/B fixture it kept recall
// and cut search queries per call from a median of 10 to 0 and the cost per
// call by two thirds at the 2027-01-01 price, when 3.8 Flash doubles to
// hydrogen's price.
const (
	defaultConcertSearchModel    = "gemini-4-hydrogen"
	defaultConcertSearchThinking = "low"
)

// Defaults for the concert-search skip windows. The freshness TTL bounds how
// long a completed search is reused; the discovery window bounds how long a
// fresh discovery suppresses re-searching. Both are env-overridable per
// environment (prod runs a longer TTL); dev/unset inherit these.
const (
	defaultSearchCacheTTL        = 24 * time.Hour
	defaultSearchDiscoveryWindow = 14 * 24 * time.Hour
	// A quiet artist (no find in 30 days) is searched weekly.
	defaultSearchQuietAfter = 30 * 24 * time.Hour
	defaultSearchQuietTTL   = 7 * 24 * time.Hour
)

// Defaults for the ticket sale discovery and reminder jobs.
const (
	// defaultPublishedSaleSearchModel is the grounded model of the single-call
	// published-sale searcher. gemini-4-hydrogen replaced gemini-3.8-flash in
	// move-ticket-sale-search-to-gemini-4-hydrogen: with a completion
	// criterion in the system instruction it found more of the fixture's sales
	// at a fifth of the cost per call at the 2027-01-01 price.
	defaultPublishedSaleSearchModel = "gemini-4-hydrogen"
	// defaultPublishedSaleSearchThinking is the published-sale searcher's thinking
	// level.
	defaultPublishedSaleSearchThinking = "low"
	// defaultSalesReminderWindow covers ticket sales that open within 7
	// days. Stages due within that horizon are evaluated each scan run.
	defaultSalesReminderWindow = 7 * 24 * time.Hour
)

// PublishedSaleSearchModel returns the model of the published-sale searcher.
// Resolution: env override (GCP_GEMINI_SEARCH_MODEL_EXTRACT, set per job) →
// built-in default. It does not share the concert searcher's default.
func (c *GCPConfig) PublishedSaleSearchModel() string {
	if c.GeminiSearchModelExtract != "" {
		return c.GeminiSearchModelExtract
	}
	return defaultPublishedSaleSearchModel
}

// PublishedSaleSearchThinking returns the thinking level of the
// published-sale searcher. Resolution: GCP_GEMINI_SEARCH_THINKING_EXTRACT →
// GCP_GEMINI_SEARCH_THINKING_LEVEL → built-in default.
func (c *GCPConfig) PublishedSaleSearchThinking() string {
	if c.GeminiSearchThinkingExtract != "" {
		return c.GeminiSearchThinkingExtract
	}
	if c.GeminiSearchThinkingLevel != "" {
		return c.GeminiSearchThinkingLevel
	}
	return defaultPublishedSaleSearchThinking
}

// SalesReminderScanWindow returns the reminder scan look-ahead window.
// Resolution: env override (GCP_SALES_REMINDER_WINDOW) → built-in default.
func (c *GCPConfig) SalesReminderScanWindow() time.Duration {
	if c.SalesReminderWindow > 0 {
		return c.SalesReminderWindow
	}
	return defaultSalesReminderWindow
}

// SearchCacheTTL returns the concert-search freshness window. Resolution:
// env override (GCP_GEMINI_SEARCH_CACHE_TTL) → built-in default.
func (c *GCPConfig) SearchCacheTTL() time.Duration {
	if c.GeminiSearchCacheTTL > 0 {
		return c.GeminiSearchCacheTTL
	}
	return defaultSearchCacheTTL
}

// SearchDiscoveryWindow returns the post-discovery skip window. Resolution:
// env override (GCP_GEMINI_SEARCH_DISCOVERY_WINDOW) → built-in default.
func (c *GCPConfig) SearchDiscoveryWindow() time.Duration {
	if c.GeminiSearchDiscoveryWindow > 0 {
		return c.GeminiSearchDiscoveryWindow
	}
	return defaultSearchDiscoveryWindow
}

// SearchQuietAfter returns how long after its last find an artist counts as
// quiet. Resolution: env override (GCP_GEMINI_SEARCH_QUIET_AFTER) → built-in
// default.
func (c *GCPConfig) SearchQuietAfter() time.Duration {
	if c.GeminiSearchQuietAfter > 0 {
		return c.GeminiSearchQuietAfter
	}
	return defaultSearchQuietAfter
}

// SearchQuietTTL returns the freshness window of a quiet artist's search.
// Resolution: env override (GCP_GEMINI_SEARCH_QUIET_TTL) → built-in default.
func (c *GCPConfig) SearchQuietTTL() time.Duration {
	if c.GeminiSearchQuietTTL > 0 {
		return c.GeminiSearchQuietTTL
	}
	return defaultSearchQuietTTL
}

// ConcertSearchModel returns the model name for the concert searcher's
// grounded call. Resolution: env override (GCP_GEMINI_SEARCH_MODEL_EXTRACT)
// → built-in default.
func (c *GCPConfig) ConcertSearchModel() string {
	if c.GeminiSearchModelExtract != "" {
		return c.GeminiSearchModelExtract
	}
	return defaultConcertSearchModel
}

// ConcertSearchThinkingLevel returns the thinking level for the concert
// searcher's grounded call. Resolution: GCP_GEMINI_SEARCH_THINKING_EXTRACT →
// GCP_GEMINI_SEARCH_THINKING_LEVEL → built-in default.
func (c *GCPConfig) ConcertSearchThinkingLevel() string {
	if c.GeminiSearchThinkingExtract != "" {
		return c.GeminiSearchThinkingExtract
	}
	if c.GeminiSearchThinkingLevel != "" {
		return c.GeminiSearchThinkingLevel
	}
	return defaultConcertSearchThinking
}

// VAPIDConfig holds the Web Push VAPID key pair and contact information.
type VAPIDConfig struct {
	// PublicKey is the VAPID public key used by the browser to identify the push service.
	PublicKey string `envconfig:"VAPID_PUBLIC_KEY"`

	// PrivateKey is the VAPID private key used to sign push notification requests.
	PrivateKey string `envconfig:"VAPID_PRIVATE_KEY"`

	// Contact is the mailto: URI sent to push services for administrative contact.
	Contact string `envconfig:"VAPID_CONTACT" default:"mailto:support@liverty-music.app"`
}

// JWTConfig represents JWT authentication configuration.
type JWTConfig struct {
	// OIDC Issuer URL (e.g., https://your-zitadel-instance.com)
	Issuer string `envconfig:"OIDC_ISSUER_URL" required:"true"`

	// AcceptedIssuers is an optional comma-separated list of additional accepted JWT issuers.
	// When set, tokens from any listed issuer are accepted in addition to Issuer.
	// Use this during Option C migration to accept tokens from a second identity provider.
	// If empty, only Issuer is accepted.
	AcceptedIssuers []string `envconfig:"JWT_ACCEPTED_ISSUERS"`

	// JWKS refresh interval for key rotation
	JWKSRefreshInterval time.Duration `envconfig:"JWKS_REFRESH_INTERVAL" default:"15m"`

	// ZitadelInternalURL is the sign-in service's cluster-internal base URL
	// (http://zitadel-api.zitadel.svc.cluster.local:80). The key fetches and
	// the token checks go there with the issuer's host in the instance
	// headers. Required outside local; local calls the issuer.
	ZitadelInternalURL string `envconfig:"ZITADEL_INTERNAL_URL"`
}

// SignInCheckConfig holds the audiences the API servers require in a token
// and the keys they ask the sign-in service with whether a token is active
// (introspection). Each key belongs to one API application and is mounted
// only on that API's deployment; the organizer API's audience is
// ServerConfig.OrganizerConsoleProjectID.
type SignInCheckConfig struct {
	// ProductProjectID is the Zitadel project of the fan app: the audience
	// the fan API requires. Required outside local on the fan workload.
	ProductProjectID string `envconfig:"ZITADEL_PRODUCT_PROJECT_ID"`

	// AdminConsoleProjectID is the Zitadel `admin-console` project: the
	// audience the admin console API requires. Required outside local on the
	// admin workload.
	AdminConsoleProjectID string `envconfig:"ZITADEL_ADMIN_CONSOLE_PROJECT_ID"`

	// FanAPIKeyPath is the file path to the fan API's introspection key.
	// Required outside local on the fan workload, refused on the others.
	FanAPIKeyPath string `envconfig:"ZITADEL_INTROSPECTION_KEY_FOR_FAN_API_PATH"`

	// AdminConsoleAPIKeyPath is the file path to the admin console API's
	// introspection key. Required outside local on the admin workload,
	// refused on the others.
	AdminConsoleAPIKeyPath string `envconfig:"ZITADEL_INTROSPECTION_KEY_FOR_ADMIN_CONSOLE_API_PATH"`

	// OrganizerConsoleAPIKeyPath is the file path to the organizer API's
	// introspection key. Required outside local on the organizer workload,
	// refused on the others.
	OrganizerConsoleAPIKeyPath string `envconfig:"ZITADEL_INTROSPECTION_KEY_FOR_ORGANIZER_CONSOLE_API_PATH"`
}

// GoroutineLeakConfig configures goroutine-leak detection (Go 1.27 GA
// `goroutineleak` profile). It exposes two surfaces:
//   - an internal-only pprof HTTP listener (Host:Port) for on-demand full
//     profiles — this listener must never be added to a public Service/ingress;
//   - a periodic in-process sampler that counts leaked goroutines and publishes
//     the `backend_goroutine_leak_count` OTel gauge for alerting.
//
// Every long-running process runs it; there is deliberately no setting to turn
// it off, since a process that does not sample looks the same as one without
// leaks.
type GoroutineLeakConfig struct {
	// Host to bind the internal pprof listener to. Defaults to loopback so the
	// unauthenticated profiling surface is reachable only from inside the pod
	// (e.g. via `kubectl port-forward`), never from an in-cluster peer — a
	// defense-in-depth complement to the port being absent from any Service.
	Host string `envconfig:"DEBUG_HOST" default:"127.0.0.1"`

	// Port for the internal pprof listener. Set it per process when several run on
	// one machine. Distinct from the Connect-RPC,
	// admin, webhook, and health ports; not exposed on any public route.
	Port int `envconfig:"DEBUG_PORT" default:"6060"`

	// SampleInterval is how often the leak-detection GC runs and the gauge is
	// refreshed. Coarse by design: the profile analysis inspects the runtime's
	// goroutine set, and a wedge that matters persists for minutes.
	SampleInterval time.Duration `envconfig:"GOROUTINE_LEAK_SAMPLE_INTERVAL" default:"2m"`
}

// WebhookSettings is the HTTP server configuration for the listener of the
// Zitadel Actions v2 and Stripe webhooks. It runs on a separate port and Service
// (`fan-api-webhook-svc`) from the public Connect-RPC server. The load balancer
// routes only `/stripe-webhook` to it.
//
// `PreAccessTokenAudience` pins the `aud` claim the handler's WebhookValidator
// requires. It MUST match the value registered on the corresponding Zitadel
// Target in Pulumi, otherwise every webhook call fails 401 (signature OK,
// audience mismatch).
type WebhookSettings struct {
	// MaxRequestBytes is the largest call the webhook server reads.
	MaxRequestBytes int64 `envconfig:"LIMIT_WEBHOOK_REQUEST_BYTES" default:"1048576"`

	// Port to listen on for webhook traffic.
	Port int `envconfig:"WEBHOOK_PORT" default:"9090"`

	// Host to bind to.
	Host string `envconfig:"WEBHOOK_HOST" default:"0.0.0.0"`

	// Read header timeout.
	ReadHeaderTimeout time.Duration `envconfig:"WEBHOOK_READ_HEADER_TIMEOUT" default:"5s"`

	// Read timeout.
	ReadTimeout time.Duration `envconfig:"WEBHOOK_READ_TIMEOUT" default:"5s"`

	// Idle timeout. Longer than the 600s the load balancer in front of the
	// Stripe webhook keeps its connections (see ServerSettings.IdleTimeout).
	IdleTimeout time.Duration `envconfig:"WEBHOOK_IDLE_TIMEOUT" default:"620s"`

	// PreAccessTokenAudience is the expected `aud` claim for webhook JWTs
	// delivered to `POST /pre-access-token`. Must match the audience
	// registered on the corresponding Zitadel Target.
	PreAccessTokenAudience string `envconfig:"WEBHOOK_PRE_ACCESS_TOKEN_AUDIENCE" default:"urn:liverty-music:webhook:pre-access-token"`

	// LoginEventSigningKey is the HMAC signing key for the login-event Target
	// (`POST /account-login-event`, the account.login source). The Target uses
	// PAYLOAD_TYPE_JSON; Zitadel signs each body with this key and the handler
	// verifies the `ZITADEL-Signature` header against it. Sourced from a secret
	// (Zitadel generates it at Target creation). Required outside local; when
	// empty (local development) the handler answers every request with 503,
	// because an HMAC with an empty key would verify a body signed with "".
	LoginEventSigningKey string `envconfig:"WEBHOOK_LOGIN_EVENT_SIGNING_KEY"`

	// PasskeyEventSigningKey is the HMAC signing key for the passkey-event
	// Target (`POST /passkey-event`, the passkey added and removed notices).
	// Optional, so an API workload starts before the secret is synced: when
	// empty the handler answers every request with 503 and announces nothing
	// (an HMAC with an empty key would verify a body signed with "").
	PasskeyEventSigningKey string `envconfig:"WEBHOOK_PASSKEY_EVENT_SIGNING_KEY"`

	// PasswordSetupRefusalSigningKey is the HMAC signing key for the
	// password-setup-refusal Target (`POST /refuse-password-setup`, the
	// request executions on the password-setting API methods). Optional, so
	// an API workload starts before the secret is synced: when empty the
	// handler answers 503, which still refuses the request.
	PasswordSetupRefusalSigningKey string `envconfig:"WEBHOOK_PASSWORD_SETUP_REFUSAL_SIGNING_KEY"`

	// ProductOrgID is the Zitadel id of the product organization, the one
	// fans' identities belong to. The passkey-event handler announces only
	// notices about identities of this organization; without it the handler
	// answers 503 and announces nothing.
	ProductOrgID string `envconfig:"ZITADEL_PRODUCT_ORG_ID"`
}

// ArtistHeroMirrorConfig is the configuration for the artist-hero-mirror job.
// It embeds BaseConfig and adds the served bucket the hero images are written to.
type ArtistHeroMirrorConfig struct {
	BaseConfig

	// StorageBucket is the CDN-served GCS bucket the job writes
	// cdn/artists/{artist_id}/{fanart_image_id}/{width}.webp objects to.
	StorageBucket string `envconfig:"STORAGE_BUCKET"`
}

// Validate validates ArtistHeroMirrorConfig including base checks. Outside
// local the served bucket is required.
func (c *ArtistHeroMirrorConfig) Validate() error {
	if err := c.BaseConfig.Validate(); err != nil {
		return err
	}
	if c.IsLocal() {
		return nil
	}
	return requireSet(envVar{"STORAGE_BUCKET", c.StorageBucket})
}

// MusicCatalogImportConfig is the configuration for the musicbrainz-import
// job, which keeps Liverty Music's copy of the music catalog current.
type MusicCatalogImportConfig struct {
	BaseConfig

	// Markets lists the markets the copy decides relevance for, each a
	// country and a language joined by a colon, separated by commas
	// ("JP:ja", "JP:ja,KR:ko"). A new market takes effect at the next run.
	// It has no default: a job that does not know its markets would decide
	// relevance for none.
	Markets string `envconfig:"MUSIC_CATALOG_MARKETS" required:"true"`

	// DumpBaseURL is the download site of the catalog's full exports.
	DumpBaseURL string `envconfig:"MUSIC_CATALOG_DUMP_BASE_URL" default:"https://data.metabrainz.org/pub/musicbrainz/data/fullexport/"`
}

// Validate validates MusicCatalogImportConfig including base checks. The
// markets' format is checked where they are parsed (entity.ParseMarkets), at
// startup of the job.
func (c *MusicCatalogImportConfig) Validate() error {
	if err := c.BaseConfig.Validate(); err != nil {
		return err
	}
	if c.Markets == "" {
		return fmt.Errorf("MUSIC_CATALOG_MARKETS must not be empty")
	}
	if c.DumpBaseURL == "" {
		return fmt.Errorf("MUSIC_CATALOG_DUMP_BASE_URL must not be empty")
	}
	return nil
}

// ListeningImportConfig is the configuration of the listenbrainz-import job,
// which replaces the similar artists with those worked out from the newest
// listening dump.
type ListeningImportConfig struct {
	BaseConfig

	// DumpBaseURL is the download site of the listening service's full dumps.
	DumpBaseURL string `envconfig:"LISTENING_DUMP_BASE_URL" default:"https://data.metabrainz.org/pub/musicbrainz/listenbrainz/fullexport/"`
}

// Validate validates ListeningImportConfig including base checks.
func (c *ListeningImportConfig) Validate() error {
	if err := c.BaseConfig.Validate(); err != nil {
		return err
	}
	if c.DumpBaseURL == "" {
		return fmt.Errorf("LISTENING_DUMP_BASE_URL must not be empty")
	}
	return nil
}

// IdentityConfig is the configuration for the identity service, the only
// workload that holds identity-provider credentials. It has no database and
// no messaging: it serves one listener per calling workload and a gRPC health
// check, and reaches only the identity provider.
type IdentityConfig struct {
	// Environment is one of local, development, staging or production.
	Environment string `envconfig:"ENVIRONMENT" required:"true"`

	// ShutdownTimeout bounds the graceful shutdown.
	ShutdownTimeout time.Duration `envconfig:"SHUTDOWN_TIMEOUT" default:"30s"`

	// Logging configuration
	Logging LoggingConfig `envconfig:""`

	// Telemetry configuration
	Telemetry TelemetryConfig `envconfig:""`

	// GoroutineLeak configures the goroutine leak detection.
	GoroutineLeak GoroutineLeakConfig `envconfig:""`

	// IssuerURL is the identity provider's issuer URL, which also serves its
	// management API.
	IssuerURL string `envconfig:"OIDC_ISSUER_URL"`

	// ZitadelInternalURL is the sign-in service's cluster-internal base URL
	// (http://zitadel-api.zitadel.svc.cluster.local:80). Every call to the
	// sign-in service (token, gRPC) goes there with the issuer's host in the
	// instance headers. Required outside local; local calls the issuer.
	ZitadelInternalURL string `envconfig:"ZITADEL_INTERNAL_URL"`

	// ZitadelMachineKeyForBackendAppPath is the file path to the `backend-app`
	// key (ORG_USER_MANAGER on the product org): verification emails and fan
	// identity removal.
	ZitadelMachineKeyForBackendAppPath string `envconfig:"ZITADEL_MACHINE_KEY_FOR_BACKEND_APP_PATH"`

	// ZitadelMachineKeyForFanPasskeyRecoveryPath is the file path to the
	// `fan-passkey-recovery` key (ORG_OWNER on the product org): passkey
	// registration links.
	ZitadelMachineKeyForFanPasskeyRecoveryPath string `envconfig:"ZITADEL_MACHINE_KEY_FOR_FAN_PASSKEY_RECOVERY_PATH"`

	// ZitadelMachineKeyForOrganizerProvisionerPath is the file path to the
	// `organizer-provisioner` key (IAM_ORG_MANAGER): Organizers' Organizations.
	ZitadelMachineKeyForOrganizerProvisionerPath string `envconfig:"ZITADEL_MACHINE_KEY_FOR_ORGANIZER_PROVISIONER_PATH"`

	// OrganizerConsoleProjectID is the Zitadel `organizer-console` project id,
	// granted to each Organizer's Organization.
	OrganizerConsoleProjectID string `envconfig:"ORGANIZER_CONSOLE_PROJECT_ID"`

	// Listeners are the identity service's ports.
	Listeners IdentityListeners `envconfig:""`
}

// IdentityListeners are the identity service's listeners: one per calling
// workload, each serving only that workload's procedures, and the health
// check.
type IdentityListeners struct {
	// Host to bind every listener to.
	Host string `envconfig:"SERVER_HOST" default:"localhost"`

	// HealthPort serves the gRPC health check for the kubelet probes.
	HealthPort int `envconfig:"HEALTH_PORT" default:"8080"`

	// WorkflowWorkerPort serves the workflow worker's procedures.
	WorkflowWorkerPort int `envconfig:"IDENTITY_WORKFLOW_WORKER_PORT" default:"9100"`

	// AdminConsoleAPIPort serves the admin console API's procedures.
	AdminConsoleAPIPort int `envconfig:"IDENTITY_ADMIN_CONSOLE_API_PORT" default:"9101"`

	// HandlerTimeout bounds one request.
	HandlerTimeout time.Duration `envconfig:"SERVER_HANDLER_TIMEOUT" default:"30s"`
}

// Validate validates IdentityConfig. The identity service exists only to use
// the identity-provider keys, so the issuer, the three keys and the
// organizer-console project are required in every environment.
func (c *IdentityConfig) Validate() error {
	if err := validateEnvironmentAndLogging(c.Environment, c.Logging); err != nil {
		return err
	}
	ports := []int{c.Listeners.HealthPort, c.Listeners.WorkflowWorkerPort, c.Listeners.AdminConsoleAPIPort}
	seen := make(map[int]bool, len(ports))
	for _, p := range ports {
		if p <= 0 || p > 65535 || seen[p] {
			return fmt.Errorf("identity ports (health %d, workflow worker %d, admin console API %d) must be valid and distinct",
				c.Listeners.HealthPort, c.Listeners.WorkflowWorkerPort, c.Listeners.AdminConsoleAPIPort)
		}
		seen[p] = true
	}
	required := []envVar{
		{"OIDC_ISSUER_URL", c.IssuerURL},
		{"ORGANIZER_CONSOLE_PROJECT_ID", c.OrganizerConsoleProjectID},
		{"ZITADEL_MACHINE_KEY_FOR_BACKEND_APP_PATH", c.ZitadelMachineKeyForBackendAppPath},
		{"ZITADEL_MACHINE_KEY_FOR_FAN_PASSKEY_RECOVERY_PATH", c.ZitadelMachineKeyForFanPasskeyRecoveryPath},
		{"ZITADEL_MACHINE_KEY_FOR_ORGANIZER_PROVISIONER_PATH", c.ZitadelMachineKeyForOrganizerProvisionerPath},
	}
	if !c.IsLocal() {
		required = append(required,
			envVar{"TELEMETRY_OTLP_ENDPOINT", c.Telemetry.OTLPEndpoint},
			envVar{"ZITADEL_INTERNAL_URL", c.ZitadelInternalURL},
		)
	}
	var missing []string
	for _, v := range required {
		if strings.TrimSpace(v.value) == "" {
			missing = append(missing, v.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("required but not set: %s", strings.Join(missing, ", "))
	}
	return nil
}

// IsLocal returns true if the environment is "local".
func (c *IdentityConfig) IsLocal() bool {
	return c.Environment == "local"
}

// SeriesImageProcessorConfig is the configuration of the series image process
// (cmd/series-image-processor), the only process that decodes an image a person
// uploaded. It has no database, storage or secret setting, and must get none:
// whoever takes the process over through a crafted image holds everything it
// can read.
type SeriesImageProcessorConfig struct {
	// Environment is one of local, development, staging or production.
	Environment string `envconfig:"ENVIRONMENT" required:"true"`

	// ShutdownTimeout bounds the graceful shutdown.
	ShutdownTimeout time.Duration `envconfig:"SHUTDOWN_TIMEOUT" default:"30s"`

	// Logging configuration
	Logging LoggingConfig `envconfig:""`

	// Telemetry configuration
	Telemetry TelemetryConfig `envconfig:""`

	// GoroutineLeak configures the goroutine leak detection.
	GoroutineLeak GoroutineLeakConfig `envconfig:""`

	// Listeners are the process's ports.
	Listeners SeriesImageProcessorListeners `envconfig:""`
}

// SeriesImageProcessorListeners are the listeners of the series image process:
// one for the workflow worker and one for the kubelet's probes, so that the
// network policy can admit each caller to its own port.
type SeriesImageProcessorListeners struct {
	// Host to bind both listeners to.
	Host string `envconfig:"SERVER_HOST" default:"localhost"`

	// HealthPort serves the gRPC health check for the kubelet probes.
	HealthPort int `envconfig:"HEALTH_PORT" default:"8080"`

	// WorkflowWorkerPort serves SeriesImageService to the workflow worker.
	WorkflowWorkerPort int `envconfig:"SERIES_IMAGE_WORKFLOW_WORKER_PORT" default:"9100"`

	// HandlerTimeout bounds one request, the wait for another image included.
	HandlerTimeout time.Duration `envconfig:"SERVER_HANDLER_TIMEOUT" default:"60s"`
}

// Validate validates SeriesImageProcessorConfig: outside local the telemetry
// endpoint, the only address the process may connect to, is required.
func (c *SeriesImageProcessorConfig) Validate() error {
	if err := validateEnvironmentAndLogging(c.Environment, c.Logging); err != nil {
		return err
	}
	health, worker := c.Listeners.HealthPort, c.Listeners.WorkflowWorkerPort
	if health <= 0 || health > 65535 || worker <= 0 || worker > 65535 || health == worker {
		return fmt.Errorf("series image processor ports (health %d, workflow worker %d) must be valid and distinct", health, worker)
	}
	if c.Environment == "local" {
		return nil
	}
	return requireSet(envVar{"TELEMETRY_OTLP_ENDPOINT", c.Telemetry.OTLPEndpoint})
}

// validateEnvironmentAndLogging checks the settings every workload shares:
// the environment and the log level and format.
func validateEnvironmentAndLogging(environment string, logging LoggingConfig) error {
	if !slices.Contains([]string{"local", "development", "staging", "production"}, environment) {
		return fmt.Errorf("invalid environment: %s", environment)
	}
	if !slices.Contains([]string{"debug", "info", "warn", "error"}, logging.Level) {
		return fmt.Errorf("invalid log level: %s", logging.Level)
	}
	if !slices.Contains([]string{"json", "text"}, logging.Format) {
		return fmt.Errorf("invalid log format: %s", logging.Format)
	}
	return nil
}

// envVar pairs an environment variable's name with its loaded value.
type envVar struct {
	name  string
	value string
}

// requireSet fails naming every variable whose value is empty, so a single
// startup error lists everything a deployment is missing.
func requireSet(vars ...envVar) error {
	var missing []string
	for _, v := range vars {
		if strings.TrimSpace(v.value) == "" {
			missing = append(missing, v.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("required outside local but not set: %s", strings.Join(missing, ", "))
	}
	return nil
}

// validateEmailDomains returns an error naming the variable when one of domains
// is not a bare domain: an empty entry (a trailing comma), one with a space or
// an address. Such an entry would match no email, or one without a domain.
func validateEmailDomains(name string, domains []string) error {
	for _, d := range domains {
		if d == "" || strings.ContainsFunc(d, func(r rune) bool { return r == '@' || unicode.IsSpace(r) }) {
			return fmt.Errorf("%s: %q is not an email domain", name, d)
		}
	}
	return nil
}

// Loadable constrains the config types that can be loaded from environment variables.
// LoggingConfig is loadable on its own so a process can build its logger
// before, and independently of, its workload config.
type Loadable interface {
	ServerConfig | JobConfig | ArtistHeroMirrorConfig | MusicCatalogImportConfig | ListeningImportConfig | IdentityConfig | SeriesImageProcessorConfig | WorkerConfig | LoggingConfig
}

// Load loads configuration from environment variables into the specified workload config type.
func Load[T Loadable]() (*T, error) {
	var cfg T

	if err := envconfig.Process("", &cfg); err != nil {
		return nil, fmt.Errorf("failed to load configuration: %w", err)
	}

	return &cfg, nil
}

// Validate validates the GCPConfig fields:
//   - GeminiSearchThinkingLevel / Extract: each must be one of "", "minimal", "low", "medium", "high"
//   - GeminiConcertSearchServiceTier: "flex" or "standard" ("" only when the
//     struct is built without envconfig, and sends no tier)
//   - GeminiSearchCacheTTL / DiscoveryWindow / QuietAfter / QuietTTL: not negative
func (c *GCPConfig) Validate() error {
	// validThinkingLevels must mirror the set accepted by
	// gemini.thinkingLevelFromConfig (searcher.go). Keeping these in sync
	// prevents a misconfiguration where the env-var passes Validate but
	// later silently degrades to ThinkingLevelUnspecified at runtime.
	validThinkingLevels := []string{"", "minimal", "low", "medium", "high"}
	if !slices.Contains(validThinkingLevels, c.GeminiSearchThinkingLevel) {
		return fmt.Errorf("invalid GCP_GEMINI_SEARCH_THINKING_LEVEL: %q (allowed: \"\", minimal, low, medium, high)", c.GeminiSearchThinkingLevel)
	}
	if !slices.Contains(validThinkingLevels, c.GeminiSearchThinkingExtract) {
		return fmt.Errorf("invalid GCP_GEMINI_SEARCH_THINKING_EXTRACT: %q (allowed: \"\", minimal, low, medium, high)", c.GeminiSearchThinkingExtract)
	}
	if !slices.Contains([]string{"", "flex", "standard"}, c.GeminiConcertSearchServiceTier) {
		return fmt.Errorf("invalid GCP_GEMINI_CONCERT_SEARCH_SERVICE_TIER: %q (allowed: flex, standard)", c.GeminiConcertSearchServiceTier)
	}
	// A non-parseable duration already fails at envconfig.Process (Load);
	// here we reject negatives so a stray "-1h" cannot disable the cache.
	if c.GeminiSearchCacheTTL < 0 {
		return fmt.Errorf("invalid GCP_GEMINI_SEARCH_CACHE_TTL: %s (must be >= 0)", c.GeminiSearchCacheTTL)
	}
	if c.GeminiSearchDiscoveryWindow < 0 {
		return fmt.Errorf("invalid GCP_GEMINI_SEARCH_DISCOVERY_WINDOW: %s (must be >= 0)", c.GeminiSearchDiscoveryWindow)
	}
	if c.GeminiSearchQuietAfter < 0 {
		return fmt.Errorf("invalid GCP_GEMINI_SEARCH_QUIET_AFTER: %s (must be >= 0)", c.GeminiSearchQuietAfter)
	}
	if c.GeminiSearchQuietTTL < 0 {
		return fmt.Errorf("invalid GCP_GEMINI_SEARCH_QUIET_TTL: %s (must be >= 0)", c.GeminiSearchQuietTTL)
	}
	return nil
}

// Validate validates BaseConfig fields shared by all workloads:
//   - Database port: 1-65535 range
//   - Environment: local, development, staging, or production
//   - Log level: debug, info, warn, or error
//   - Log format: json or text
//   - Database instance connection name and OTLP endpoint: required for
//     non-local environments
func (c *BaseConfig) Validate() error {
	if c.Database.Port <= 0 || c.Database.Port > 65535 {
		return fmt.Errorf("invalid database port: %d", c.Database.Port)
	}

	if err := validateEnvironmentAndLogging(c.Environment, c.Logging); err != nil {
		return err
	}

	if !c.IsLocal() && c.Database.InstanceConnectionName == "" {
		return fmt.Errorf("database instance connection name is required for non-local environments")
	}

	if !c.IsLocal() {
		return requireSet(envVar{"TELEMETRY_OTLP_ENDPOINT", c.Telemetry.OTLPEndpoint})
	}

	return nil
}

// Validate validates ServerConfig including base checks plus server-specific rules:
//   - Server port: 1-65535 range
//   - CORS allowed origins: required for non-local environments
//   - JWT issuer: required
//   - JWKS refresh interval: must be positive
//   - API_WORKLOAD and every credential, bucket and URL the servers use:
//     required for non-local environments (see validateWorkloadSettings)
func (c *ServerConfig) Validate() error {
	if err := c.BaseConfig.Validate(); err != nil {
		return err
	}

	if err := c.GCP.Validate(); err != nil {
		return err
	}

	if err := c.validateAuthentication(); err != nil {
		return err
	}

	if err := c.validatePorts(); err != nil {
		return err
	}

	if err := c.validateOrigins(); err != nil {
		return err
	}

	if c.Webhook.PreAccessTokenAudience == "" {
		return fmt.Errorf("webhook pre-access-token audience is required")
	}

	if err := c.PocketSign.Validate(); err != nil {
		return err
	}

	if err := c.Stripe.Validate(); err != nil {
		return err
	}

	if err := validateStripeMode(c.Stripe.SecretKey, c.Stripe.Mode, c.IsLocal()); err != nil {
		return err
	}

	if _, err := c.EmailVerification.Key(); err != nil {
		return err
	}

	if c.Workload != "" && !slices.Contains(apiWorkloads, c.Workload) {
		return fmt.Errorf("invalid API_WORKLOAD: %q (allowed: %s)", c.Workload, strings.Join(apiWorkloads, ", "))
	}

	if !c.IsLocal() {
		return c.validateWorkloadSettings()
	}

	return nil
}

// validateOrigins requires, outside local, the CORS allowed origins of the fan
// and the organizer servers.
func (c *ServerConfig) validateOrigins() error {
	if c.IsLocal() {
		return nil
	}
	if len(c.Server.AllowedOrigins) == 0 {
		return fmt.Errorf("CORS allowed origins are required for non-local environments")
	}
	if len(c.Server.OrganizerAllowedOrigins) == 0 {
		return fmt.Errorf("organizer CORS allowed origins are required for non-local environments")
	}
	return nil
}

// validateAuthentication checks the JWT issuer and its JWKS refresh interval
// and the fan web origin.
func (c *ServerConfig) validateAuthentication() error {
	if c.JWT.Issuer == "" {
		return fmt.Errorf("JWT issuer is required")
	}

	if err := validateOrigin(c.FanWebBaseURL, c.IsLocal()); err != nil {
		return fmt.Errorf("invalid FAN_WEB_BASE_URL: %w", err)
	}

	if c.JWT.JWKSRefreshInterval <= 0 {
		return fmt.Errorf("JWT JWKS refresh interval must be positive")
	}
	return nil
}

// validatePorts checks that the fan, admin, organizer, reception and webhook
// ports are valid and distinct, so the webhook listener stays off the public
// Gateway.
func (c *ServerConfig) validatePorts() error {
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		return fmt.Errorf("invalid server port: %d", c.Server.Port)
	}

	if c.Webhook.Port <= 0 || c.Webhook.Port > 65535 {
		return fmt.Errorf("invalid webhook port: %d", c.Webhook.Port)
	}

	if c.Webhook.Port == c.Server.Port {
		return fmt.Errorf("webhook port %d must differ from server port to keep webhook listener off the public Gateway", c.Webhook.Port)
	}

	if c.Server.OrganizerPort <= 0 || c.Server.OrganizerPort > 65535 {
		return fmt.Errorf("invalid organizer server port: %d", c.Server.OrganizerPort)
	}

	if c.Server.ReceptionPort <= 0 || c.Server.ReceptionPort > 65535 {
		return fmt.Errorf("invalid reception server port: %d", c.Server.ReceptionPort)
	}

	// All five ports (fan, admin, organizer, reception, webhook) must be distinct.
	ports := []int{c.Server.Port, c.Server.AdminPort, c.Server.OrganizerPort, c.Server.ReceptionPort, c.Webhook.Port}
	seen := make(map[int]bool, len(ports))
	for _, p := range ports {
		if seen[p] {
			return fmt.Errorf("all server ports (fan %d, admin %d, organizer %d, reception %d, webhook %d) must be unique",
				c.Server.Port, c.Server.AdminPort, c.Server.OrganizerPort, c.Server.ReceptionPort, c.Webhook.Port)
		}
		seen[p] = true
	}
	return nil
}

// API workloads: the deployments that run the API binary.
const (
	WorkloadFan       = "fan"
	WorkloadAdmin     = "admin"
	WorkloadOrganizer = "organizer"
	WorkloadReception = "reception"
)

var apiWorkloads = []string{WorkloadFan, WorkloadAdmin, WorkloadOrganizer, WorkloadReception}

// validateWorkloadSettings requires, outside local, every setting the API
// servers use. Each deployment builds the usecases of all of them, so the
// requirements are the same for every workload except the identity service's
// URL, which the admin and fan workloads need, the Organizer console project id
// on the admin workload, and the fan app's client id on the fan workload.
func (c *ServerConfig) validateWorkloadSettings() error {
	if c.Workload == "" {
		return fmt.Errorf("API_WORKLOAD is required outside local (allowed: %s)", strings.Join(apiWorkloads, ", "))
	}

	required := []envVar{
		{"ADMIN_CORS_ALLOWED_ORIGINS", strings.Join(c.Server.AdminAllowedOrigins, ",")},
		{"CDN_BASE_URL", c.CDNBaseURL},
		{"POCKET_SIGN_BASE_URL", c.PocketSign.BaseURL},
		{"POCKET_SIGN_CALLBACK_URL", c.PocketSign.CallbackURL},
		{"POCKET_SIGN_TENANT_ID", c.PocketSign.TenantID},
		{"POCKET_SIGN_TOKEN", c.PocketSign.Token},
		{"RECEPTION_CORS_ALLOWED_ORIGINS", strings.Join(c.Server.ReceptionAllowedOrigins, ",")},
		{"STORAGE_BUCKET", c.StorageBucket},
		{"STORAGE_INTERNAL_BUCKET", c.StorageInternalBucket},
		{"STRIPE_FOLLOW_PLAN_ARENA_PRICE_ID", c.Stripe.FollowPlan.ArenaPriceID},
		{"STRIPE_FOLLOW_PLAN_BILLING_PORTAL_CONFIGURATION_ID", c.Stripe.FollowPlan.BillingPortalConfigurationID},
		{"STRIPE_FOLLOW_PLAN_HALL_PRICE_ID", c.Stripe.FollowPlan.HallPriceID},
		{"STRIPE_ONBOARDING_RETURN_URL", c.Stripe.OnboardingReturnURL},
		{"STRIPE_SECRET_KEY", c.Stripe.SecretKey},
		{"STRIPE_WEBHOOK_SIGNING_SECRET", c.Stripe.WebhookSigningSecret},
		{"VAPID_PRIVATE_KEY", c.VAPID.PrivateKey},
		{"VAPID_PUBLIC_KEY", c.VAPID.PublicKey},
		{"WEBHOOK_LOGIN_EVENT_SIGNING_KEY", c.Webhook.LoginEventSigningKey},
		{"ZITADEL_INTERNAL_URL", c.JWT.ZitadelInternalURL},
	}
	required = append(required, c.ownWorkloadSettings()...)
	if err := requireSet(required...); err != nil {
		return err
	}
	if err := c.refuseForeignSignInKeys(); err != nil {
		return err
	}

	u, err := url.Parse(c.Stripe.OnboardingReturnURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("invalid STRIPE_ONBOARDING_RETURN_URL: %q (must be an absolute https URL)", c.Stripe.OnboardingReturnURL)
	}

	return nil
}

// ownWorkloadSettings returns the settings this API workload needs beyond
// those every one of them needs (see validateWorkloadSettings).
func (c *ServerConfig) ownWorkloadSettings() []envVar {
	keys := c.SignInCheck
	switch c.Workload {
	case WorkloadAdmin:
		return []envVar{
			{"IDENTITY_SERVICE_URL", c.IdentityServiceURL},
			{"ORGANIZER_CONSOLE_PROJECT_ID", c.OrganizerConsoleProjectID},
			{"ZITADEL_ADMIN_CONSOLE_PROJECT_ID", keys.AdminConsoleProjectID},
			{"ZITADEL_INTROSPECTION_KEY_FOR_ADMIN_CONSOLE_API_PATH", keys.AdminConsoleAPIKeyPath},
		}
	case WorkloadFan:
		return []envVar{
			{"EMAIL_VERIFICATION_CODE_KEY", c.EmailVerification.CodeKey},
			{"FAN_OIDC_CLIENT_ID", c.FanClientID},
			{"ZITADEL_PRODUCT_PROJECT_ID", keys.ProductProjectID},
			{"ZITADEL_INTROSPECTION_KEY_FOR_FAN_API_PATH", keys.FanAPIKeyPath},
		}
	case WorkloadOrganizer:
		return []envVar{
			{"ORGANIZER_CONSOLE_PROJECT_ID", c.OrganizerConsoleProjectID},
			{"ZITADEL_INTROSPECTION_KEY_FOR_ORGANIZER_CONSOLE_API_PATH", keys.OrganizerConsoleAPIKeyPath},
		}
	}
	return nil
}

// refuseForeignSignInKeys fails when this workload is given another API's
// introspection key: each key is mounted only on its own API.
func (c *ServerConfig) refuseForeignSignInKeys() error {
	own := map[string]string{
		WorkloadFan:       "ZITADEL_INTROSPECTION_KEY_FOR_FAN_API_PATH",
		WorkloadAdmin:     "ZITADEL_INTROSPECTION_KEY_FOR_ADMIN_CONSOLE_API_PATH",
		WorkloadOrganizer: "ZITADEL_INTROSPECTION_KEY_FOR_ORGANIZER_CONSOLE_API_PATH",
	}[c.Workload]
	var foreign []string
	for _, k := range []envVar{
		{"ZITADEL_INTROSPECTION_KEY_FOR_FAN_API_PATH", c.SignInCheck.FanAPIKeyPath},
		{"ZITADEL_INTROSPECTION_KEY_FOR_ADMIN_CONSOLE_API_PATH", c.SignInCheck.AdminConsoleAPIKeyPath},
		{"ZITADEL_INTROSPECTION_KEY_FOR_ORGANIZER_CONSOLE_API_PATH", c.SignInCheck.OrganizerConsoleAPIKeyPath},
	} {
		if k.name != own && strings.TrimSpace(k.value) != "" {
			foreign = append(foreign, k.name)
		}
	}
	if len(foreign) > 0 {
		return fmt.Errorf("%s must not be set on the %s workload: each introspection key belongs to its own API", strings.Join(foreign, ", "), c.Workload)
	}
	return nil
}

// ProvisionsOrganizers reports whether this process provisions Organizers'
// Organizations (and runs the provisioning reconciler). Outside local only the admin
// workload does; local does whenever the identity service's URL is set.
func (c *ServerConfig) ProvisionsOrganizers() bool {
	if c.IsLocal() {
		return c.IdentityServiceURL != ""
	}
	return c.Workload == WorkloadAdmin
}

// Validate validates JobConfig including base checks.
func (c *JobConfig) Validate() error {
	if err := c.BaseConfig.Validate(); err != nil {
		return err
	}
	return c.GCP.Validate()
}

// GetDSN returns the database connection string.
func (c DatabaseConfig) GetDSN() string {
	dsn := fmt.Sprintf("host=%s port=%d user=%s dbname=%s sslmode=%s",
		c.Host, c.Port, c.User, c.Name, c.SSLMode)
	if c.Schema != "" {
		dsn += fmt.Sprintf(" search_path=%s,public", c.Schema)
	}
	return dsn
}

// IsDevelopment returns true if the environment is "development".
func (c *BaseConfig) IsDevelopment() bool {
	return c.Environment == "development"
}

// IsProduction returns true if the environment is "production".
func (c *BaseConfig) IsProduction() bool {
	return c.Environment == "production"
}

// IsStaging returns true if the environment is "staging".
func (c *BaseConfig) IsStaging() bool {
	return c.Environment == "staging"
}

// IsLocal returns true if the environment is "local".
func (c *BaseConfig) IsLocal() bool {
	return c.Environment == "local"
}

// PocketSignConfig holds the Pocket Sign Stamp API credentials.
// When any of BaseURL, Token, TenantID, or CallbackURL is empty the DI layer
// selects the StubVerifier so local development and environments without a
// vendor contract stay inert.
//
// Environment variables:
//   - POCKET_SIGN_BASE_URL      — e.g. https://verify.mock.p8n.app (mock), https://verify.test.p8n.app (sandbox), or https://verify.p8n.app (prod)
//   - POCKET_SIGN_TOKEN         — Bearer token from the Pocket Sign Platform Stamp tenant screen
//   - POCKET_SIGN_TENANT_ID     — Tenant ID for the X-Tenant-ID header required by Stamp
//   - POCKET_SIGN_CALLBACK_URL  — Frontend callback URL the verification provider's app redirects to after card reading (must be https)
type PocketSignConfig struct {
	// BaseURL is the Pocket Sign Stamp API base URL.
	// Mock:            https://verify.mock.p8n.app
	// Test (sandbox):  https://verify.test.p8n.app
	// Production:      https://verify.p8n.app
	BaseURL string `envconfig:"POCKET_SIGN_BASE_URL"`

	// Token is the Bearer token issued by the Pocket Sign Platform Stamp
	// tenant screen. Sourced from a GSM secret in non-local environments.
	Token string `envconfig:"POCKET_SIGN_TOKEN"`

	// TenantID is the Pocket Sign tenant identifier sent as the X-Tenant-ID
	// request header on every Stamp API call. Required alongside Token.
	TenantID string `envconfig:"POCKET_SIGN_TENANT_ID"`

	// CallbackURL is the frontend URL that the verification provider's app redirects back to
	// after the fan completes card reading. It is sent to CreateSession as the
	// callback_url field. Must be an https URL.
	CallbackURL string `envconfig:"POCKET_SIGN_CALLBACK_URL"`
}

// IsConfigured reports whether all four required fields are non-empty, i.e. the
// real Pocket Sign Stamp client should be used instead of the stub.
func (c PocketSignConfig) IsConfigured() bool {
	return c.BaseURL != "" && c.Token != "" && c.TenantID != "" && c.CallbackURL != ""
}

// Validate guards against a partial or bogus Pocket Sign configuration that
// would otherwise ship silently. It requires that all four fields are set
// together, and that BaseURL is an https URL on the Pocket Sign domain
// (*.p8n.app), and that CallbackURL is also https. An entirely empty config is
// valid (verification is a lane; the stub is used).
func (c PocketSignConfig) Validate() error {
	allEmpty := c.BaseURL == "" && c.Token == "" && c.TenantID == "" && c.CallbackURL == ""
	if allEmpty {
		return nil // unconfigured — stub verifier is used.
	}

	// Partial configuration is a misconfiguration — all four fields must be
	// set together or not at all.
	if c.BaseURL == "" {
		return fmt.Errorf("POCKET_SIGN_BASE_URL must be set when other POCKET_SIGN_* fields are present")
	}
	if c.Token == "" {
		return fmt.Errorf("POCKET_SIGN_TOKEN must be set when other POCKET_SIGN_* fields are present")
	}
	if c.TenantID == "" {
		return fmt.Errorf("POCKET_SIGN_TENANT_ID must be set when other POCKET_SIGN_* fields are present")
	}
	if c.CallbackURL == "" {
		return fmt.Errorf("POCKET_SIGN_CALLBACK_URL must be set when other POCKET_SIGN_* fields are present")
	}

	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return fmt.Errorf("invalid POCKET_SIGN_BASE_URL: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("POCKET_SIGN_BASE_URL must be https, got %q", u.Scheme)
	}
	if host := u.Hostname(); host != "p8n.app" && !strings.HasSuffix(host, ".p8n.app") {
		return fmt.Errorf("POCKET_SIGN_BASE_URL host %q is not a Pocket Sign endpoint (expected *.p8n.app); refusing to send Bearer token to an unexpected host", host)
	}

	cu, err := url.Parse(c.CallbackURL)
	if err != nil {
		return fmt.Errorf("invalid POCKET_SIGN_CALLBACK_URL: %w", err)
	}
	if cu.Scheme != "https" {
		return fmt.Errorf("POCKET_SIGN_CALLBACK_URL must be https, got %q", cu.Scheme)
	}

	return nil
}

// PostHogConfig holds the credentials required by the PostHog product-
// analytics client. When ProjectAPIKey is empty (or whitespace-only),
// the analytics-consumer logs a warning and acknowledges messages
// without forwarding — matching the optional-dependency pattern used
// by VAPID and Zitadel in local development.
type PostHogConfig struct {
	// APIHost is the PostHog ingestion endpoint. Defaults to the EU
	// Cloud endpoint, which is the only production destination per
	// the introduce-analytics-tool OpenSpec change.
	APIHost string `envconfig:"POSTHOG_API_HOST" default:"https://eu.i.posthog.com"`

	// ProjectAPIKey is the PostHog public project API key. Sourced
	// from GCP Secret Manager via the workload ConfigMap; left empty
	// in local development to disable forwarding.
	ProjectAPIKey string `envconfig:"POSTHOG_PROJECT_API_KEY"`

	// PersonalAPIKey is the PostHog personal API key required for local
	// feature-flag evaluation (periodic flag-definition sync). Unlike
	// ProjectAPIKey it is a private credential and MUST be sourced from a
	// secret, never a plaintext ConfigMap. Left empty in local
	// development and whenever backend feature flags are not in use, in
	// which case the FeatureFlagEvaluator is not constructed and all
	// flags resolve to their call-site defaults.
	PersonalAPIKey string `envconfig:"POSTHOG_PERSONAL_API_KEY"`
}

// StripeConfig holds configuration for the Stripe payment provider.
//
// The secret key value is sourced at runtime from GCP Secret Manager via ESO
// and injected into the pod as STRIPE_SECRET_KEY. Stripe KYC and live-mode
// activation are external prerequisites; see the cloud-provisioning repo.
// When SecretKey is empty the binary uses a no-op payment adapter.
type StripeConfig struct {
	// SecretKey is the Stripe secret API key used to authenticate server-side
	// requests (PaymentIntent create/retrieve/cancel/capture). Its mode must be
	// the one Mode declares. Left empty in local development to disable payment
	// processing.
	SecretKey string `envconfig:"STRIPE_SECRET_KEY"`

	// Mode is the Stripe mode this environment declares, test or live.
	// Required outside local whenever SecretKey is set.
	Mode string `envconfig:"STRIPE_MODE"`

	// OnboardingReturnURL is the URL the Stripe-hosted Connect onboarding flow
	// redirects the Organizer to after completing (or abandoning) verification.
	// Typically the organizer console's payout settings page. Required outside
	// local; left empty in local development, where the noop adapter never
	// follows the URL.
	OnboardingReturnURL string `envconfig:"STRIPE_ONBOARDING_RETURN_URL"`

	// WebhookSigningSecret is the signing secret for the Stripe webhook
	// endpoint (whsec_...) used to verify the Stripe-Signature header on
	// inbound webhook deliveries. Sourced from GCP Secret Manager via ESO and
	// injected as STRIPE_WEBHOOK_SIGNING_SECRET. Required whenever SecretKey is
	// set — see StripeConfig.Validate for why a half-configured Stripe setup is
	// refused at startup rather than degraded at request time.
	WebhookSigningSecret string `envconfig:"STRIPE_WEBHOOK_SIGNING_SECRET"`

	// FollowPlan names the Stripe objects of the paid follow plans. Required
	// whenever SecretKey is set.
	FollowPlan StripeFollowPlanConfig `envconfig:""`
}

// StripeFollowPlanConfig names the Stripe objects of the paid follow plans,
// which cloud-provisioning creates (runbook docs/runbooks/stripe-follow-plans.md
// there) and copies into the fan-api ConfigMap. The backend reads both Prices
// at startup and refuses to start when one differs from the tier table.
type StripeFollowPlanConfig struct {
	// HallPriceID is the monthly Price of the Hall tier (price_...).
	HallPriceID string `envconfig:"STRIPE_FOLLOW_PLAN_HALL_PRICE_ID"`

	// ArenaPriceID is the monthly Price of the Arena tier (price_...).
	ArenaPriceID string `envconfig:"STRIPE_FOLLOW_PLAN_ARENA_PRICE_ID"`

	// BillingPortalConfigurationID is the Billing Portal configuration
	// (bpc_...) of the fan's billing page, which allows only updating the card
	// and reading receipts.
	BillingPortalConfigurationID string `envconfig:"STRIPE_FOLLOW_PLAN_BILLING_PORTAL_CONFIGURATION_ID"`
}

// requiredVars returns the follow plan settings as required variables.
func (c StripeFollowPlanConfig) requiredVars() []envVar {
	return []envVar{
		{"STRIPE_FOLLOW_PLAN_ARENA_PRICE_ID", c.ArenaPriceID},
		{"STRIPE_FOLLOW_PLAN_BILLING_PORTAL_CONFIGURATION_ID", c.BillingPortalConfigurationID},
		{"STRIPE_FOLLOW_PLAN_HALL_PRICE_ID", c.HallPriceID},
	}
}

// Validate requires every follow plan setting when Stripe is configured
// (secretKey set): a fan could otherwise be shown a plan the backend cannot
// charge for.
func (c StripeFollowPlanConfig) Validate(secretKey string) error {
	if secretKey == "" {
		return nil
	}
	var missing []string
	for _, v := range c.requiredVars() {
		if strings.TrimSpace(v.value) == "" {
			missing = append(missing, v.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("required when STRIPE_SECRET_KEY is set but not set: %s", strings.Join(missing, ", "))
	}
	return nil
}

// Validate refuses a half-configured Stripe setup, using the same
// all-or-nothing rule as [PocketSignConfig.Validate]: unconfigured is a valid
// state, partially configured is not.
//
// With no SecretKey there is no Stripe integration at all — the adapters fall
// back to their noop implementations. That state is allowed only in local
// development: outside local, ServerConfig.Validate requires the key on every
// API workload.
//
// Once SecretKey IS set the service moves real money, and the webhook signing
// secret stops being optional: without it the handler cannot verify a single
// inbound delivery, so every refund and dispute event is rejected. Nothing
// surfaces that. Sales and payouts keep working, the pod stays healthy, probes
// pass, and the failure only becomes visible when a chargeback quietly fails to
// claw money back.
//
// That is exactly how it went wrong in prod: the Secret was added to the
// Deployment as an optional envFrom before it existed, the pod started happily
// without it, and nothing flagged the gap for eight hours. Failing at startup
// turns that silent hole into a crash loop with a message naming the variable.
func (c StripeConfig) Validate() error {
	if c.SecretKey == "" {
		return nil // unconfigured — noop adapters are used.
	}

	if c.WebhookSigningSecret == "" {
		return fmt.Errorf(
			"STRIPE_WEBHOOK_SIGNING_SECRET must be set when STRIPE_SECRET_KEY is present: " +
				"without it the webhook handler rejects every inbound delivery, so refunds " +
				"and disputes are silently never processed")
	}

	return c.FollowPlan.Validate(c.SecretKey)
}

const (
	stripeModeTest = "test"
	stripeModeLive = "live"
)

// SellsPaidFollowPlans reports whether a fan may start paying for a follow
// plan. In production that needs live mode: in test mode Stripe accepts its
// published test cards, which would give a paid tier away.
func (c *ServerConfig) SellsPaidFollowPlans() bool {
	return !c.IsProduction() || c.Stripe.Mode == stripeModeLive
}

// validateStripeMode refuses a Stripe secret key whose mode differs from the
// one the environment declares, so that a deployment meant for the sandbox
// never charges real money and a production deployment never silently takes
// test payments. Outside local the mode must be declared. Without a key there
// is nothing to check. In live mode the key must be a restricted one, whose
// permissions are chosen one by one, so that a leaked key or a wrong call can
// do no more than the backend needs.
//
// The errors never contain any part of the key.
func validateStripeMode(secretKey, declared string, isLocal bool) error {
	if secretKey == "" {
		return nil
	}
	switch declared {
	case "":
		if isLocal {
			return nil
		}
		return fmt.Errorf("STRIPE_MODE must be set to %s or %s when STRIPE_SECRET_KEY is present", stripeModeTest, stripeModeLive)
	case stripeModeTest, stripeModeLive:
	default:
		return fmt.Errorf("invalid STRIPE_MODE: %q (allowed: %s, %s)", declared, stripeModeTest, stripeModeLive)
	}
	for _, mode := range []string{stripeModeTest, stripeModeLive} {
		// Secret keys and restricted keys.
		if strings.HasPrefix(secretKey, "sk_"+mode+"_") || strings.HasPrefix(secretKey, "rk_"+mode+"_") {
			if mode != declared {
				return fmt.Errorf("STRIPE_SECRET_KEY is a %s-mode key but STRIPE_MODE declares %s", mode, declared)
			}
			if mode == stripeModeLive && strings.HasPrefix(secretKey, "sk_") {
				return errors.New("STRIPE_SECRET_KEY is an unrestricted key; live mode requires a restricted key (rk_live_)")
			}
			return nil
		}
	}
	return fmt.Errorf("STRIPE_SECRET_KEY has the mode of no Stripe key: it starts with none of sk_test_, rk_test_, sk_live_, rk_live_")
}

// validateOrigin checks that raw is an absolute origin: https (or http when
// allowHTTP), a host, and no path, query, fragment or user info.
func validateOrigin(raw string, allowHTTP bool) error {
	if raw == "" {
		return fmt.Errorf("must not be empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse %q: %w", raw, err)
	}
	if u.Scheme != "https" && (!allowHTTP || u.Scheme != "http") {
		return fmt.Errorf("%q must use https", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("%q has no host", raw)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("%q must be an origin without path, query, fragment or user info", raw)
	}
	return nil
}
