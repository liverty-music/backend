package config

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// validWebhookSettings returns a WebhookSettings that passes Validate.
// Port is 9090 (distinct from the default server port of 8080) and the
// audience is the production default.
func validWebhookSettings() WebhookSettings {
	return WebhookSettings{
		Port:                   9090,
		PreAccessTokenAudience: "urn:liverty-music:webhook:pre-access-token",
		MaxRequestBytes:        1048576,
	}
}

func TestLoad_ServerConfig(t *testing.T) {
	tests := []struct {
		name    string
		envVars map[string]string
		want    *ServerConfig
		wantErr bool
	}{
		// @spec components/infrastructure/fan/api/server/rate-limiting "Default values when not configured"
		{
			name: "load with default values",
			envVars: map[string]string{
				"ENVIRONMENT":      "local",
				"DATABASE_NAME":    "defaultdb",
				"DATABASE_USER":    "defaultuser",
				"GCP_PROJECT_ID":   "test-project",
				"OIDC_ISSUER_URL":  "https://test-issuer.com",
				"FAN_WEB_BASE_URL": "http://localhost:9000",
			},
			want: &ServerConfig{
				Environment:     "local",
				ShutdownTimeout: 30 * time.Second,
				Database: DatabaseConfig{
					Host:              "localhost",
					Port:              5432,
					Name:              "defaultdb",
					User:              "defaultuser",
					SSLMode:           "disable",
					Schema:            "app",
					MaxOpenConns:      10,
					MaxIdleConns:      2,
					ConnMaxLifetime:   1800,
					MaxConnIdleTime:   600,
					HealthCheckPeriod: 60,
				},
				Logging: LoggingConfig{
					Level:         "info",
					Format:        "json",
					Structured:    true,
					IncludeCaller: false,
				},
				Telemetry: TelemetryConfig{
					OTLPEndpoint:   "",
					ServiceName:    "go-backend-scaffold",
					ServiceVersion: "1.0.0",
					SamplerRatio:   1.0,
				},
				GoroutineLeak: GoroutineLeakConfig{
					Host:           "127.0.0.1",
					Port:           6060,
					SampleInterval: 2 * time.Minute,
				},
				Server: ServerSettings{
					Port:                    8080,
					Host:                    "localhost",
					ReadHeaderTimeout:       5 * time.Second,
					ReadTimeout:             30 * time.Second,
					HandlerTimeout:          30 * time.Second,
					IdleTimeout:             620 * time.Second,
					AllowedOrigins:          nil,
					AdminPort:               8090,
					AdminAllowedOrigins:     nil,
					OrganizerPort:           8091,
					ReceptionPort:           8092,
					OrganizerAllowedOrigins: nil,
					RateLimit:               RateLimitConfig{AuthRPS: 10, AuthBurst: 100, AnonRPS: 30, AnonBurst: 60},
					MaxRequestBytes:         262144,
				},
				Webhook: WebhookSettings{
					Port:                   9090,
					Host:                   "0.0.0.0",
					ReadHeaderTimeout:      5 * time.Second,
					ReadTimeout:            5 * time.Second,
					IdleTimeout:            620 * time.Second,
					PreAccessTokenAudience: "urn:liverty-music:webhook:pre-access-token",
					MaxRequestBytes:        1048576,
				},
				GCP: GCPConfig{
					ProjectID: "test-project",
					Location:  "us-central1",

					GeminiConcertSearchServiceTier: "flex",
				},
				JWT: JWTConfig{
					Issuer:              "https://test-issuer.com",
					JWKSRefreshInterval: 15 * time.Minute,
				},
				VAPID: VAPIDConfig{
					Contact: "mailto:support@liverty-music.app",
				},
				Limits: APILimitsConfig{
					VerificationEmailsPerAddress: 3,
					VerificationEmailsPerUser:    3,
					VerificationEmailsPerUserDay: 10,
					NewArtistsPerHour:            1500,
					PushSubscriptionsPerUser:     10,
				},
				FanWebBaseURL: "http://localhost:9000",
				Stripe:        StripeConfig{},
			},
		},
		{
			name: "load with custom values",
			envVars: map[string]string{
				"ENVIRONMENT":                "production",
				"SHUTDOWN_TIMEOUT":           "15s",
				"SERVER_PORT":                "9090",
				"SERVER_HOST":                "0.0.0.0",
				"SERVER_READ_HEADER_TIMEOUT": "200ms",
				"SERVER_READ_TIMEOUT":        "2s",
				"SERVER_HANDLER_TIMEOUT":     "10s",
				"SERVER_IDLE_TIMEOUT":        "45s",
				"ADMIN_SERVER_PORT":          "9190",
				"ADMIN_CORS_ALLOWED_ORIGINS": "https://admin.example.com",
				"DATABASE_NAME":              "testdb",
				"DATABASE_USER":              "testuser",
				"LOGGING_LEVEL":              "debug",
				"LOGGING_FORMAT":             "text",
				"GCP_PROJECT_ID":             "custom-project",
				"OIDC_ISSUER_URL":            "https://custom-issuer.com",
				"JWKS_REFRESH_INTERVAL":      "30m",
				"FAN_WEB_BASE_URL":           "https://liverty-music.app",
			},
			want: &ServerConfig{
				Environment:     "production",
				ShutdownTimeout: 15 * time.Second,
				Database: DatabaseConfig{
					Host:              "localhost",
					Port:              5432,
					Name:              "testdb",
					User:              "testuser",
					SSLMode:           "disable",
					Schema:            "app",
					MaxOpenConns:      10,
					MaxIdleConns:      2,
					ConnMaxLifetime:   1800,
					MaxConnIdleTime:   600,
					HealthCheckPeriod: 60,
				},
				Logging: LoggingConfig{
					Level:         "debug",
					Format:        "text",
					Structured:    true,
					IncludeCaller: false,
				},
				Telemetry: TelemetryConfig{
					OTLPEndpoint:   "",
					ServiceName:    "go-backend-scaffold",
					ServiceVersion: "1.0.0",
					SamplerRatio:   1.0,
				},
				GoroutineLeak: GoroutineLeakConfig{
					Host:           "127.0.0.1",
					Port:           6060,
					SampleInterval: 2 * time.Minute,
				},
				Server: ServerSettings{
					Port:                    9090,
					Host:                    "0.0.0.0",
					ReadHeaderTimeout:       200 * time.Millisecond,
					ReadTimeout:             2 * time.Second,
					HandlerTimeout:          10 * time.Second,
					IdleTimeout:             45 * time.Second,
					AllowedOrigins:          nil,
					AdminPort:               9190,
					AdminAllowedOrigins:     []string{"https://admin.example.com"},
					OrganizerPort:           8091,
					ReceptionPort:           8092,
					OrganizerAllowedOrigins: nil,
					RateLimit:               RateLimitConfig{AuthRPS: 10, AuthBurst: 100, AnonRPS: 30, AnonBurst: 60},
					MaxRequestBytes:         262144,
				},
				Webhook: WebhookSettings{
					Port:                   9090,
					Host:                   "0.0.0.0",
					ReadHeaderTimeout:      5 * time.Second,
					ReadTimeout:            5 * time.Second,
					IdleTimeout:            620 * time.Second,
					PreAccessTokenAudience: "urn:liverty-music:webhook:pre-access-token",
					MaxRequestBytes:        1048576,
				},
				GCP: GCPConfig{
					ProjectID: "custom-project",
					Location:  "us-central1",

					GeminiConcertSearchServiceTier: "flex",
				},
				JWT: JWTConfig{
					Issuer:              "https://custom-issuer.com",
					JWKSRefreshInterval: 30 * time.Minute,
				},
				VAPID: VAPIDConfig{
					Contact: "mailto:support@liverty-music.app",
				},
				Limits: APILimitsConfig{
					VerificationEmailsPerAddress: 3,
					VerificationEmailsPerUser:    3,
					VerificationEmailsPerUserDay: 10,
					NewArtistsPerHour:            1500,
					PushSubscriptionsPerUser:     10,
				},
				FanWebBaseURL: "https://liverty-music.app",
				Stripe:        StripeConfig{},
			},
		},
		{
			// A missing ENVIRONMENT used to default to local, which skips every
			// check that only applies outside local development.
			name: "fail without ENVIRONMENT",
			envVars: map[string]string{
				"DATABASE_NAME":    "testdb",
				"DATABASE_USER":    "testuser",
				"OIDC_ISSUER_URL":  "https://test-issuer.com",
				"FAN_WEB_BASE_URL": "https://liverty-music.app",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for key, value := range tt.envVars {
				t.Setenv(key, value)
			}

			got, err := Load[ServerConfig]()
			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestLoad_JobConfig(t *testing.T) {
	t.Run("loads without OIDC_ISSUER_URL", func(t *testing.T) {
		t.Setenv("ENVIRONMENT", "local")
		t.Setenv("DATABASE_NAME", "testdb")
		t.Setenv("DATABASE_USER", "testuser")

		got, err := Load[JobConfig]()
		require.NoError(t, err)
		assert.Equal(t, "testdb", got.Database.Name)
		assert.Equal(t, "local", got.Environment)
	})
}

func TestLoad_WorkerConfig_SettlementDisputeBufferDays(t *testing.T) {
	t.Run("defaults to the 7 days of the API", func(t *testing.T) {
		t.Setenv("ENVIRONMENT", "local")
		t.Setenv("DATABASE_NAME", "testdb")
		t.Setenv("DATABASE_USER", "testuser")

		got, err := Load[WorkerConfig]()
		require.NoError(t, err)
		assert.Equal(t, 7, got.SettlementDisputeBufferDays)
	})

	t.Run("reads the variable the API reads", func(t *testing.T) {
		t.Setenv("ENVIRONMENT", "local")
		t.Setenv("DATABASE_NAME", "testdb")
		t.Setenv("DATABASE_USER", "testuser")
		t.Setenv("STRIPE_SETTLEMENT_DISPUTE_BUFFER_DAYS", "14")

		got, err := Load[WorkerConfig]()
		require.NoError(t, err)
		assert.Equal(t, 14, got.SettlementDisputeBufferDays)
	})
}

func TestServerConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		config  *ServerConfig
		wantErr bool
	}{
		{
			name:    "valid development config",
			config:  validNonLocalServerConfig(WorkloadFan),
			wantErr: false,
		},
		{
			name: "missing connection name in development",
			config: &ServerConfig{
				Environment: "development",
				Database:    DatabaseConfig{Port: 5432},
				Logging:     LoggingConfig{Level: "info", Format: "json"},
				Server:      ServerSettings{Port: 8080},
				JWT: JWTConfig{
					Issuer:              "https://test-issuer.com",
					JWKSRefreshInterval: 15 * time.Minute,
				},
				FanWebBaseURL: "https://liverty-music.app",
			},
			wantErr: true,
		},
		{
			name: "missing allowed origins in development",
			config: &ServerConfig{
				Environment: "development",
				Database: DatabaseConfig{
					Port:                   5432,
					InstanceConnectionName: "project:region:instance",
				},
				Logging: LoggingConfig{Level: "info", Format: "json"},
				Server:  ServerSettings{Port: 8080},
			},
			wantErr: true,
		},
		{
			name: "valid local config without connection name",
			config: &ServerConfig{
				Environment: "local",
				Database:    DatabaseConfig{Port: 5432},
				Logging:     LoggingConfig{Level: "info", Format: "json"},
				Server:      ServerSettings{Port: 8080, AdminPort: 8090, OrganizerPort: 8091, ReceptionPort: 8092},
				Webhook:     validWebhookSettings(),
				JWT: JWTConfig{
					Issuer:              "https://test-issuer.com",
					JWKSRefreshInterval: 15 * time.Minute,
				},
				FanWebBaseURL: "https://liverty-music.app",
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestJobConfig_Validate(t *testing.T) {
	t.Run("valid local", func(t *testing.T) {
		cfg := &JobConfig{
			Environment: "local",
			Database:    DatabaseConfig{Port: 5432},
			Logging:     LoggingConfig{Level: "info", Format: "json"},
		}
		assert.NoError(t, cfg.Validate())
	})

	t.Run("valid development", func(t *testing.T) {
		cfg := &JobConfig{
			Environment: "development",
			Database: DatabaseConfig{
				Port:                   5432,
				InstanceConnectionName: "project:region:instance",
			},
			Logging:   LoggingConfig{Level: "info", Format: "json"},
			Telemetry: TelemetryConfig{OTLPEndpoint: "otel-collector:4318"},
		}
		assert.NoError(t, cfg.Validate())
	})

	t.Run("missing OTLP endpoint in development", func(t *testing.T) {
		cfg := &JobConfig{
			Environment: "development",
			Database: DatabaseConfig{
				Port:                   5432,
				InstanceConnectionName: "project:region:instance",
			},
			Logging: LoggingConfig{Level: "info", Format: "json"},
		}
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "TELEMETRY_OTLP_ENDPOINT")
	})
}

func TestGCPConfig_ConcertSearchResolution(t *testing.T) {
	t.Parallel()

	type want struct {
		model    string
		thinking string
	}
	tests := []struct {
		name string
		cfg  GCPConfig
		want want
	}{
		{
			name: "defaults applied when unset",
			cfg:  GCPConfig{},
			want: want{model: "gemini-4-hydrogen", thinking: "low"},
		},
		{
			name: "extract overrides take precedence",
			cfg:  GCPConfig{GeminiSearchModelExtract: "gemini-3.6-flash", GeminiSearchThinkingExtract: "medium", GeminiSearchThinkingLevel: "high"},
			want: want{model: "gemini-3.6-flash", thinking: "medium"},
		},
		{
			name: "shared thinking level used when extract level unset",
			cfg:  GCPConfig{GeminiSearchThinkingLevel: "high"},
			want: want{model: "gemini-4-hydrogen", thinking: "high"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want.model, tt.cfg.ConcertSearchModel())
			assert.Equal(t, tt.want.thinking, tt.cfg.ConcertSearchThinkingLevel())
		})
	}
}

func TestGCPConfig_SalesPhaseSearchResolution(t *testing.T) {
	t.Run("env overrides take precedence", func(t *testing.T) {
		c := GCPConfig{GeminiSearchModelExtract: "gemini-3.6-flash", GeminiSearchThinkingExtract: "medium", GeminiSearchThinkingLevel: "high"}
		assert.Equal(t, "gemini-3.6-flash", c.PublishedSaleSearchModel())
		assert.Equal(t, "medium", c.PublishedSaleSearchThinking())
	})
	t.Run("thinking falls back to the workload level", func(t *testing.T) {
		c := GCPConfig{GeminiSearchThinkingLevel: "high"}
		assert.Equal(t, "high", c.PublishedSaleSearchThinking())
	})
	t.Run("defaults applied when unset", func(t *testing.T) {
		c := GCPConfig{}
		assert.Equal(t, "gemini-4-hydrogen", c.PublishedSaleSearchModel())
		assert.Equal(t, "low", c.PublishedSaleSearchThinking())
	})
}

func TestGCPConfig_SearchCacheTTLResolution(t *testing.T) {
	t.Run("env override takes precedence", func(t *testing.T) {
		c := GCPConfig{GeminiSearchCacheTTL: 72 * time.Hour}
		assert.Equal(t, 72*time.Hour, c.SearchCacheTTL())
	})
	t.Run("default applied when unset", func(t *testing.T) {
		c := GCPConfig{}
		assert.Equal(t, defaultSearchCacheTTL, c.SearchCacheTTL())
		assert.Equal(t, 24*time.Hour, c.SearchCacheTTL())
	})
}

func TestGCPConfig_SearchDiscoveryWindowResolution(t *testing.T) {
	t.Run("env override takes precedence", func(t *testing.T) {
		c := GCPConfig{GeminiSearchDiscoveryWindow: 168 * time.Hour}
		assert.Equal(t, 168*time.Hour, c.SearchDiscoveryWindow())
	})
	t.Run("default applied when unset", func(t *testing.T) {
		c := GCPConfig{}
		assert.Equal(t, defaultSearchDiscoveryWindow, c.SearchDiscoveryWindow())
		assert.Equal(t, 14*24*time.Hour, c.SearchDiscoveryWindow())
	})
}

func TestGCPConfig_SearchQuietResolution(t *testing.T) {
	t.Run("env override takes precedence", func(t *testing.T) {
		c := GCPConfig{GeminiSearchQuietAfter: 240 * time.Hour, GeminiSearchQuietTTL: 48 * time.Hour}
		assert.Equal(t, 240*time.Hour, c.SearchQuietAfter())
		assert.Equal(t, 48*time.Hour, c.SearchQuietTTL())
	})
	t.Run("defaults applied when unset", func(t *testing.T) {
		c := GCPConfig{}
		assert.Equal(t, 720*time.Hour, c.SearchQuietAfter())
		assert.Equal(t, 168*time.Hour, c.SearchQuietTTL())
	})
	t.Run("rejects negative quiet windows", func(t *testing.T) {
		err := (&GCPConfig{GeminiSearchQuietAfter: -time.Hour}).Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "GCP_GEMINI_SEARCH_QUIET_AFTER")
		err = (&GCPConfig{GeminiSearchQuietTTL: -time.Hour}).Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "GCP_GEMINI_SEARCH_QUIET_TTL")
	})
}

func TestGCPConfig_Validate_SearchDurations(t *testing.T) {
	t.Run("accepts zero (falls back to default)", func(t *testing.T) {
		c := GCPConfig{}
		assert.NoError(t, c.Validate())
	})
	t.Run("accepts positive durations", func(t *testing.T) {
		c := GCPConfig{GeminiSearchCacheTTL: 72 * time.Hour, GeminiSearchDiscoveryWindow: 336 * time.Hour}
		assert.NoError(t, c.Validate())
	})
	t.Run("rejects negative TTL", func(t *testing.T) {
		c := GCPConfig{GeminiSearchCacheTTL: -1 * time.Hour}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "GCP_GEMINI_SEARCH_CACHE_TTL")
	})
	t.Run("rejects negative discovery window", func(t *testing.T) {
		c := GCPConfig{GeminiSearchDiscoveryWindow: -1 * time.Hour}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "GCP_GEMINI_SEARCH_DISCOVERY_WINDOW")
	})
}

func TestGCPConfig_Validate_ThinkingLevel(t *testing.T) {
	for _, lvl := range []string{"", "low", "medium", "high"} {
		t.Run("accepts "+lvl, func(t *testing.T) {
			c := GCPConfig{GeminiSearchThinkingLevel: lvl}
			assert.NoError(t, c.Validate())
		})
	}
	t.Run("rejects unknown value", func(t *testing.T) {
		c := GCPConfig{GeminiSearchThinkingLevel: "ultra"}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "GCP_GEMINI_SEARCH_THINKING_LEVEL")
	})
}

func TestGCPConfig_ConcertSearchServiceTier(t *testing.T) {
	load := func(t *testing.T) *WorkerConfig {
		t.Helper()
		t.Setenv("ENVIRONMENT", "local")
		t.Setenv("DATABASE_NAME", "testdb")
		t.Setenv("DATABASE_USER", "testuser")
		got, err := Load[WorkerConfig]()
		require.NoError(t, err)
		return got
	}
	t.Run("defaults to flex", func(t *testing.T) {
		got := load(t)
		assert.Equal(t, "flex", got.GCP.GeminiConcertSearchServiceTier)
		assert.NoError(t, got.GCP.Validate())
	})
	for _, tier := range []string{"flex", "standard"} {
		t.Run("reads "+tier, func(t *testing.T) {
			t.Setenv("GCP_GEMINI_CONCERT_SEARCH_SERVICE_TIER", tier)
			got := load(t)
			assert.Equal(t, tier, got.GCP.GeminiConcertSearchServiceTier)
			assert.NoError(t, got.GCP.Validate())
		})
	}
	t.Run("rejects an unknown value", func(t *testing.T) {
		t.Setenv("GCP_GEMINI_CONCERT_SEARCH_SERVICE_TIER", "priority")
		got := load(t)
		assert.ErrorContains(t, got.GCP.Validate(), "GCP_GEMINI_CONCERT_SEARCH_SERVICE_TIER")
		assert.ErrorContains(t, got.Validate(), "GCP_GEMINI_CONCERT_SEARCH_SERVICE_TIER")
	})
}

// allSet returns a fully-configured PocketSignConfig for use in Validate tests.
func allSetPSConfig() PocketSignConfig {
	return PocketSignConfig{
		BaseURL:     "https://verify.test.p8n.app",
		Token:       "tok",
		TenantID:    "tenant-1",
		CallbackURL: "https://fan.example.app/verify/callback",
	}
}

func TestPocketSignConfig_IsConfigured(t *testing.T) {
	// True only when all four fields are present.
	assert.True(t, allSetPSConfig().IsConfigured())

	// Any single field missing → false.
	assert.False(t, PocketSignConfig{}.IsConfigured())
	assert.False(t, PocketSignConfig{Token: "tok", TenantID: "t", CallbackURL: "https://x.example.com/cb"}.IsConfigured())
	assert.False(t, PocketSignConfig{BaseURL: "https://verify.test.p8n.app", TenantID: "t", CallbackURL: "https://x.example.com/cb"}.IsConfigured())
	assert.False(t, PocketSignConfig{BaseURL: "https://verify.test.p8n.app", Token: "tok", CallbackURL: "https://x.example.com/cb"}.IsConfigured())
	assert.False(t, PocketSignConfig{BaseURL: "https://verify.test.p8n.app", Token: "tok", TenantID: "t"}.IsConfigured())
}

func TestPocketSignConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     PocketSignConfig
		wantErr string // substring; empty means no error
	}{
		{
			name: "empty is valid (stub verifier used)",
			cfg:  PocketSignConfig{},
		},
		{
			name: "all four fields set with a valid p8n.app host is valid",
			cfg:  allSetPSConfig(),
		},
		{
			name: "mock host verify.mock.p8n.app is accepted",
			cfg: PocketSignConfig{
				BaseURL:     "https://verify.mock.p8n.app",
				Token:       "tok",
				TenantID:    "tenant-mock",
				CallbackURL: "https://fan.dev.example.app/verify/callback",
			},
		},
		{
			// The apex host p8n.app (no subdomain) must also be accepted because
			// the Validate check is HasSuffix(".p8n.app") OR Hostname()=="p8n.app".
			name: "apex host p8n.app is accepted",
			cfg: PocketSignConfig{
				BaseURL:     "https://p8n.app",
				Token:       "tok",
				TenantID:    "tenant-apex",
				CallbackURL: "https://fan.example.app/verify/callback",
			},
		},
		{
			name:    "base url without token is rejected",
			cfg:     PocketSignConfig{BaseURL: "https://verify.test.p8n.app"},
			wantErr: "POCKET_SIGN_TOKEN must be set",
		},
		{
			name:    "token without base url is rejected",
			cfg:     PocketSignConfig{Token: "tok"},
			wantErr: "POCKET_SIGN_BASE_URL must be set",
		},
		{
			name: "non-https base url is rejected",
			cfg: PocketSignConfig{
				BaseURL: "http://verify.test.p8n.app", Token: "tok",
				TenantID: "t", CallbackURL: "https://fan.example.app/cb",
			},
			wantErr: "must be https",
		},
		{
			name: "non-pocketsign host is rejected",
			cfg: PocketSignConfig{
				BaseURL: "https://evil.example.com", Token: "tok",
				TenantID: "t", CallbackURL: "https://fan.example.app/cb",
			},
			wantErr: "not a Pocket Sign endpoint",
		},
		{
			name: "non-https callback url is rejected",
			cfg: PocketSignConfig{
				BaseURL: "https://verify.test.p8n.app", Token: "tok",
				TenantID: "t", CallbackURL: "http://fan.example.app/cb",
			},
			wantErr: "POCKET_SIGN_CALLBACK_URL must be https",
		},
		{
			name:    "missing tenant id is rejected",
			cfg:     PocketSignConfig{BaseURL: "https://verify.test.p8n.app", Token: "tok", CallbackURL: "https://fan.example.app/cb"},
			wantErr: "POCKET_SIGN_TENANT_ID must be set",
		},
		{
			name:    "missing callback url is rejected",
			cfg:     PocketSignConfig{BaseURL: "https://verify.test.p8n.app", Token: "tok", TenantID: "t"},
			wantErr: "POCKET_SIGN_CALLBACK_URL must be set",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// TestServerConfig_Validate_PocketSignPropagation proves that a partially-set
// PocketSignConfig causes ServerConfig.Validate to fail. This pins the
// propagation path (ServerConfig.Validate → PocketSignConfig.Validate).
func TestServerConfig_Validate_PocketSignPropagation(t *testing.T) {
	t.Parallel()

	// Partial PocketSign config: BaseURL set but Token missing.
	// The ServerConfig is otherwise valid for a local environment.
	cfg := &ServerConfig{
		Environment: "local",
		Database:    DatabaseConfig{Port: 5432},
		Logging:     LoggingConfig{Level: "info", Format: "json"},
		Server: ServerSettings{
			Port:          8080,
			AdminPort:     8090,
			OrganizerPort: 8091,
			ReceptionPort: 8092,
		},
		Webhook: validWebhookSettings(),
		JWT: JWTConfig{
			Issuer:              "https://test-issuer.com",
			JWKSRefreshInterval: 15 * time.Minute,
		},
		FanWebBaseURL: "https://liverty-music.app",
		PocketSign: PocketSignConfig{
			BaseURL: "https://verify.mock.p8n.app",
			// Token, TenantID, CallbackURL deliberately omitted — partial config.
		},
	}

	err := cfg.Validate()
	require.Error(t, err,
		"a partial PocketSign config must cause ServerConfig.Validate to fail")
	assert.Contains(t, err.Error(), "POCKET_SIGN_TOKEN must be set",
		"error message must identify the missing field")
}

func TestStripeConfig_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     StripeConfig
		wantErr string // substring; empty means no error
	}{
		{
			// Local development runs with no Stripe account at all; the noop
			// adapters stand in. Outside local, ServerConfig requires the key.
			name: "empty is valid (noop adapters used)",
			cfg:  StripeConfig{},
		},
		{
			name: "both keys and the follow plan set is valid",
			cfg: StripeConfig{
				SecretKey:            "sk_test_x",
				WebhookSigningSecret: "whsec_x",
				FollowPlan:           validFollowPlanConfig(),
			},
		},
		{
			// A fan could be shown a plan the backend cannot charge for.
			name: "secret key without the follow plan is refused",
			cfg: StripeConfig{
				SecretKey:            "sk_test_x",
				WebhookSigningSecret: "whsec_x",
				FollowPlan:           StripeFollowPlanConfig{HallPriceID: "price_hall"},
			},
			wantErr: "STRIPE_FOLLOW_PLAN_ARENA_PRICE_ID, STRIPE_FOLLOW_PLAN_BILLING_PORTAL_CONFIGURATION_ID",
		},
		{
			// The case that went wrong in prod: Stripe live enough to move
			// money, but unable to verify a single inbound delivery.
			name:    "secret key without signing secret is refused",
			cfg:     StripeConfig{SecretKey: "sk_test_x"},
			wantErr: "STRIPE_WEBHOOK_SIGNING_SECRET must be set",
		},
		{
			// A signing secret alone means no Stripe integration is active, so
			// there is nothing to half-configure.
			name: "signing secret without a secret key is valid",
			cfg:  StripeConfig{WebhookSigningSecret: "whsec_x"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.cfg.Validate()

			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr,
				"error message must name the missing variable")
		})
	}
}

// A half-configured Stripe setup must stop the whole service at startup, not
// just fail the Stripe adapter — that is what turns a silent gap into a visible
// crash loop.
func TestServerConfig_Validate_StripePropagation(t *testing.T) {
	t.Parallel()

	cfg := &ServerConfig{
		Environment: "local",
		Database:    DatabaseConfig{Port: 5432},
		Logging:     LoggingConfig{Level: "info", Format: "json"},
		Server: ServerSettings{
			Port:          8080,
			AdminPort:     8090,
			OrganizerPort: 8091,
			ReceptionPort: 8092,
		},
		Webhook: validWebhookSettings(),
		JWT: JWTConfig{
			Issuer:              "https://test-issuer.com",
			JWKSRefreshInterval: 15 * time.Minute,
		},
		Limits: APILimitsConfig{
			VerificationEmailsPerAddress: 3,
			VerificationEmailsPerUser:    3,
			VerificationEmailsPerUserDay: 10,
			NewArtistsPerHour:            1500,
			PushSubscriptionsPerUser:     10,
		},
		FanWebBaseURL: "https://liverty-music.app",
		Stripe: StripeConfig{
			SecretKey: "sk_test_x",
			// WebhookSigningSecret deliberately omitted.
		},
	}

	err := cfg.Validate()

	require.Error(t, err,
		"a half-configured Stripe setup must cause ServerConfig.Validate to fail")
	assert.Contains(t, err.Error(), "STRIPE_WEBHOOK_SIGNING_SECRET must be set",
		"error message must identify the missing field")
}

func TestLoad_ServerConfig_RequiresFanWebBaseURL(t *testing.T) {
	t.Setenv("ENVIRONMENT", "local")
	t.Setenv("DATABASE_NAME", "testdb")
	t.Setenv("DATABASE_USER", "testuser")
	t.Setenv("OIDC_ISSUER_URL", "https://test-issuer.com")

	_, err := Load[ServerConfig]()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "FAN_WEB_BASE_URL")
}

func TestValidateOrigin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		raw       string
		allowHTTP bool
		wantErr   bool
	}{
		{name: "accept an https origin", raw: "https://liverty-music.app"},
		{name: "accept an https origin with a trailing slash", raw: "https://dev.liverty-music.app/"},
		{name: "accept an http origin when allowed", raw: "http://localhost:9000", allowHTTP: true},
		{name: "reject an http origin when not allowed", raw: "http://liverty-music.app", wantErr: true},
		{name: "reject an empty value", raw: "", wantErr: true},
		{name: "reject a value without a scheme", raw: "liverty-music.app", wantErr: true},
		{name: "reject a value with a path", raw: "https://liverty-music.app/events", wantErr: true},
		{name: "reject a value with a query", raw: "https://liverty-music.app?ref=x", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateOrigin(tt.raw, tt.allowHTTP)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}

// testCodeKey is the base64 of 32 bytes, as EMAIL_VERIFICATION_CODE_KEY holds.
const testCodeKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

// validNonLocalServerConfig returns a development ServerConfig for the given
// workload that carries every setting required outside local.
func validNonLocalServerConfig(workload string) *ServerConfig {
	cfg := &ServerConfig{
		Environment: "development",
		Database: DatabaseConfig{
			Port:                   5432,
			InstanceConnectionName: "project:region:instance",
		},
		Logging:   LoggingConfig{Level: "info", Format: "json"},
		Telemetry: TelemetryConfig{OTLPEndpoint: "otel-collector:4318"},
		Workload:  workload,
		Server: ServerSettings{
			Port:                    8080,
			AdminPort:               8090,
			OrganizerPort:           8091,
			ReceptionPort:           8092,
			AllowedOrigins:          []string{"https://dev.liverty-music.app"},
			AdminAllowedOrigins:     []string{"https://admin.dev.liverty-music.app"},
			OrganizerAllowedOrigins: []string{"https://organizer.dev.liverty-music.app"},
			ReceptionAllowedOrigins: []string{"https://reception.dev.liverty-music.app"},
		},
		Webhook: WebhookSettings{
			Port:                   9090,
			PreAccessTokenAudience: "urn:liverty-music:webhook:pre-access-token",
			MaxRequestBytes:        1048576,
			LoginEventSigningKey:   "login-key",
		},
		JWT: JWTConfig{
			Issuer:              "https://test-issuer.com",
			JWKSRefreshInterval: 15 * time.Minute,
			ZitadelInternalURL:  "http://zitadel-api.zitadel.svc.cluster.local:80",
		},
		GCP:                   GCPConfig{GeminiSearchAPIKey: "gemini-key"},
		VAPID:                 VAPIDConfig{PublicKey: "vapid-pub", PrivateKey: "vapid-priv"},
		StorageInternalBucket: "storage-internal",
		StorageBucket:         "storage",
		CDNBaseURL:            "https://cdn.dev.liverty-music.app",
		FanWebBaseURL:         "https://dev.liverty-music.app",
		PocketSign: PocketSignConfig{
			BaseURL:     "https://verify.mock.p8n.app",
			Token:       "ps-token",
			TenantID:    "ps-tenant",
			CallbackURL: "https://api.dev.liverty-music.app/pocket-sign/callback",
		},
		Stripe: StripeConfig{
			SecretKey:            "sk_test_x",
			Mode:                 "test",
			WebhookSigningSecret: "whsec_x",
			OnboardingReturnURL:  "https://organizer.dev.liverty-music.app/",
			FollowPlan:           validFollowPlanConfig(),
		},
	}
	switch workload {
	case WorkloadAdmin:
		cfg.OrganizerConsoleProjectID = "organizer-console-project"
		cfg.IdentityServiceURL = "http://identity:9101"
		cfg.SignInCheck.AdminConsoleProjectID = "admin-console-project"
		cfg.SignInCheck.AdminConsoleAPIKeyPath = "/secrets/admin-console-api.json"
	case WorkloadFan:
		cfg.FanClientID = "fan-client"
		cfg.EmailVerification.CodeKey = testCodeKey
		cfg.SignInCheck.ProductProjectID = "product-project"
		cfg.SignInCheck.FanAPIKeyPath = "/secrets/fan-api.json"
	case WorkloadOrganizer:
		cfg.OrganizerConsoleProjectID = "organizer-console-project"
		cfg.SignInCheck.OrganizerConsoleAPIKeyPath = "/secrets/organizer-console-api.json"
	}
	return cfg
}

// Outside local, a missing setting must stop the server at startup with the
// variable's name, never start it with the feature switched off.
func TestServerConfig_Validate_RequiresWorkloadSettingsOutsideLocal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(c *ServerConfig)
		wantErr string // substring; empty means no error
	}{
		{name: "accept a complete fan workload", mutate: func(*ServerConfig) {}},

		{
			name:    "reject missing reception CORS origins",
			mutate:  func(c *ServerConfig) { c.Server.ReceptionAllowedOrigins = nil },
			wantErr: "RECEPTION_CORS_ALLOWED_ORIGINS",
		},
		{
			name:    "reject a reception port shared with another listener",
			mutate:  func(c *ServerConfig) { c.Server.ReceptionPort = c.Server.OrganizerPort },
			wantErr: "must be unique",
		},
		{
			name:    "reject a missing workload",
			mutate:  func(c *ServerConfig) { c.Workload = "" },
			wantErr: "API_WORKLOAD is required",
		},
		{
			name:    "reject an unknown workload",
			mutate:  func(c *ServerConfig) { c.Workload = "console" },
			wantErr: "invalid API_WORKLOAD",
		},
		{
			// The gap that blocked admin refunds: the server started without a
			// Stripe key and every payment call returned Unavailable.
			name:    "reject a missing Stripe key",
			mutate:  func(c *ServerConfig) { c.Stripe = StripeConfig{} },
			wantErr: "STRIPE_FOLLOW_PLAN_ARENA_PRICE_ID, STRIPE_FOLLOW_PLAN_BILLING_PORTAL_CONFIGURATION_ID, STRIPE_FOLLOW_PLAN_HALL_PRICE_ID, STRIPE_ONBOARDING_RETURN_URL, STRIPE_SECRET_KEY, STRIPE_WEBHOOK_SIGNING_SECRET",
		},
		{
			name: "name every missing variable at once",
			mutate: func(c *ServerConfig) {
				c.Stripe.OnboardingReturnURL = ""
				c.StorageInternalBucket = ""
				c.PocketSign = PocketSignConfig{}
			},
			wantErr: "POCKET_SIGN_BASE_URL, POCKET_SIGN_CALLBACK_URL, POCKET_SIGN_TENANT_ID, POCKET_SIGN_TOKEN, STORAGE_INTERNAL_BUCKET, STRIPE_ONBOARDING_RETURN_URL",
		},
		{
			name:    "reject a relative onboarding return URL",
			mutate:  func(c *ServerConfig) { c.Stripe.OnboardingReturnURL = "/payout" },
			wantErr: "invalid STRIPE_ONBOARDING_RETURN_URL",
		},
		{
			name: "reject an admin workload without the identity service",
			mutate: func(c *ServerConfig) {
				c.Workload = WorkloadAdmin
				c.IdentityServiceURL = ""
			},
			wantErr: "IDENTITY_SERVICE_URL, ORGANIZER_CONSOLE_PROJECT_ID",
		},
		{
			// @spec components/infrastructure/backend/process/durable-workflows "Key missing in the fan API"
			name:    "reject a fan workload without the key of the email verification codes",
			mutate:  func(c *ServerConfig) { c.EmailVerification.CodeKey = "" },
			wantErr: "required outside local but not set: EMAIL_VERIFICATION_CODE_KEY",
		},
		{
			name:    "reject a key that is not 32 bytes",
			mutate:  func(c *ServerConfig) { c.EmailVerification.CodeKey = "c2hvcnQ=" },
			wantErr: "invalid EMAIL_VERIFICATION_CODE_KEY: it must encode 32 bytes, not 5",
		},
		{
			name:    "reject a fan workload without the fan app's client id",
			mutate:  func(c *ServerConfig) { c.FanClientID = "" },
			wantErr: "FAN_OIDC_CLIENT_ID",
		},
		{
			name:    "reject a missing internal sign-in service URL",
			mutate:  func(c *ServerConfig) { c.JWT.ZitadelInternalURL = "" },
			wantErr: "ZITADEL_INTERNAL_URL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := validNonLocalServerConfig(WorkloadFan)
			tt.mutate(cfg)

			err := cfg.Validate()

			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}

	t.Run("accept a complete admin workload", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, validNonLocalServerConfig(WorkloadAdmin).Validate())
	})
}

// Each signed-in API asks the sign-in service with a key of its own and
// requires its own app's project in a token; no workload holds another's key.
//
// @spec components/infrastructure/backend/process/identity-provider-credentials "Signed-in calls keep working"
// @spec components/infrastructure/backend/process/identity-provider-credentials "API server deployment"
func TestServerConfig_Validate_SignInCheckPerWorkload(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		workload string
		mutate   func(c *ServerConfig)
		wantErr  string // substring; empty means no error
	}{
		{name: "accept a complete fan workload", workload: WorkloadFan, mutate: func(*ServerConfig) {}},
		{name: "accept a complete admin workload", workload: WorkloadAdmin, mutate: func(*ServerConfig) {}},
		{name: "accept a complete organizer workload", workload: WorkloadOrganizer, mutate: func(*ServerConfig) {}},
		{name: "accept a reception workload with no key", workload: WorkloadReception, mutate: func(*ServerConfig) {}},
		{
			name:     "reject a fan workload without its key and project",
			workload: WorkloadFan,
			mutate:   func(c *ServerConfig) { c.SignInCheck = SignInCheckConfig{} },
			wantErr:  "ZITADEL_PRODUCT_PROJECT_ID, ZITADEL_INTROSPECTION_KEY_FOR_FAN_API_PATH",
		},
		{
			name:     "reject an admin workload without its key and project",
			workload: WorkloadAdmin,
			mutate:   func(c *ServerConfig) { c.SignInCheck = SignInCheckConfig{} },
			wantErr:  "ZITADEL_ADMIN_CONSOLE_PROJECT_ID, ZITADEL_INTROSPECTION_KEY_FOR_ADMIN_CONSOLE_API_PATH",
		},
		{
			name:     "reject an organizer workload without its key and project",
			workload: WorkloadOrganizer,
			mutate: func(c *ServerConfig) {
				c.OrganizerConsoleProjectID = ""
				c.SignInCheck = SignInCheckConfig{}
			},
			wantErr: "ORGANIZER_CONSOLE_PROJECT_ID, ZITADEL_INTROSPECTION_KEY_FOR_ORGANIZER_CONSOLE_API_PATH",
		},
		{
			name:     "reject a fan workload given the admin console API's key",
			workload: WorkloadFan,
			mutate:   func(c *ServerConfig) { c.SignInCheck.AdminConsoleAPIKeyPath = "/secrets/admin-console-api.json" },
			wantErr:  "ZITADEL_INTROSPECTION_KEY_FOR_ADMIN_CONSOLE_API_PATH must not be set on the fan workload",
		},
		{
			name:     "reject a reception workload given a key",
			workload: WorkloadReception,
			mutate:   func(c *ServerConfig) { c.SignInCheck.FanAPIKeyPath = "/secrets/fan-api.json" },
			wantErr:  "ZITADEL_INTROSPECTION_KEY_FOR_FAN_API_PATH must not be set on the reception workload",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := validNonLocalServerConfig(tt.workload)
			tt.mutate(cfg)

			err := cfg.Validate()

			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// The identity service is the only process that reads a management credential of
// the identity provider.
//
// @spec components/infrastructure/backend/process/identity-provider-credentials "API server deployment"
func TestOtherProcessesReadNoManagementCredential(t *testing.T) {
	t.Parallel()
	managementKeys := func(cfg any) []string {
		return slices.DeleteFunc(envconfigNames(reflect.TypeOf(cfg)), func(name string) bool { return !strings.Contains(name, "MACHINE_KEY") })
	}

	for _, cfg := range []any{ServerConfig{}, WorkerConfig{}, JobConfig{}, SeriesImageProcessorConfig{}, ArtistHeroMirrorConfig{}, MusicCatalogImportConfig{}, ListeningImportConfig{}} {
		assert.Empty(t, managementKeys(cfg), "%T", cfg)
	}
	assert.Len(t, managementKeys(IdentityConfig{}), 3, "the name the credentials are found by")
}

// No process other than the API servers reads an introspection key.
func TestOtherProcessesReadNoIntrospectionKey(t *testing.T) {
	t.Parallel()

	for _, cfg := range []any{WorkerConfig{}, JobConfig{}, IdentityConfig{}, SeriesImageProcessorConfig{}, ArtistHeroMirrorConfig{}, ListeningImportConfig{}} {
		for _, name := range envconfigNames(reflect.TypeOf(cfg)) {
			assert.NotContains(t, name, "INTROSPECTION_KEY", "%T reads %s", cfg, name)
		}
	}
}

// envconfigNames returns every envconfig name of t's fields, nested structs
// included.
func envconfigNames(t reflect.Type) []string {
	var names []string
	for f := range t.Fields() {
		if f.Type.Kind() == reflect.Struct {
			names = append(names, envconfigNames(f.Type)...)
		}
		if name := f.Tag.Get("envconfig"); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func TestServerConfig_WorkloadDuties(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		cfg              *ServerConfig
		wantProvisioning bool
	}{
		{name: "fan does not provision organizers", cfg: validNonLocalServerConfig(WorkloadFan)},
		{name: "admin provisions organizers", cfg: validNonLocalServerConfig(WorkloadAdmin), wantProvisioning: true},
		{name: "organizer does not provision organizers", cfg: validNonLocalServerConfig(WorkloadOrganizer)},
		{name: "reception does not provision organizers", cfg: validNonLocalServerConfig(WorkloadReception)},
		{
			name: "local with the identity service provisions organizers and starts workflows",
			cfg: &ServerConfig{
				Environment:        "local",
				Stripe:             StripeConfig{SecretKey: "sk_test_x"},
				IdentityServiceURL: "http://localhost:9101",
			},
			wantProvisioning: true,
		},
		{
			name:             "local with the identity service provisions organizers",
			cfg:              &ServerConfig{Environment: "local", IdentityServiceURL: "http://localhost:9101"},
			wantProvisioning: true,
		},
		{name: "local without the identity service does not provision organizers", cfg: &ServerConfig{Environment: "local"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.wantProvisioning, tt.cfg.ProvisionsOrganizers())
		})
	}
}

// setReceiverSettings sets what the receivers of the workflow worker need: the
// keys of fanart.tv and PostHog, the buckets of the series images and the
// server that decodes them.
func setReceiverSettings(cfg *WorkerConfig) {
	cfg.EmailVerification.CodeKey = testCodeKey
	cfg.FanartTVAPIKey = "fanart-key"
	cfg.PostHog.ProjectAPIKey = "phc_x"
	cfg.AnalyticsInternalEmailDomains = []string{"team.example"}
	cfg.SeriesImageServiceURL = "http://series-image-processor:9101"
	cfg.StorageInternalBucket = "internal"
	cfg.StorageBucket = "public"
}

// validNonLocalWorkerConfig returns a WorkerConfig that passes Validate
// outside local.
func validNonLocalWorkerConfig() *WorkerConfig {
	cfg := &WorkerConfig{
		Environment: "production",
		Database: DatabaseConfig{
			Port:                   5432,
			InstanceConnectionName: "project:region:instance",
		},
		Logging:            LoggingConfig{Level: "info", Format: "json"},
		Telemetry:          TelemetryConfig{OTLPEndpoint: "otel-collector:4318"},
		GCP:                GCPConfig{ProjectID: "project", GeminiSearchAPIKey: "gemini-key"},
		IdentityServiceURL: "http://identity:9100",
		ZitadelDomain:      "https://auth.liverty-music.app",
		Postmark:           PostmarkConfig{ReplyToAddress: "support@liverty-music.app", ServerToken: "server-token"},
		VAPID:              VAPIDConfig{PublicKey: "vapid-pub", PrivateKey: "vapid-priv"},
		StripeSecretKey:    "sk_test_x",
		StripeMode:         "test",
		StripeFollowPlan:   validFollowPlanConfig(),
	}
	setReceiverSettings(cfg)
	return cfg
}

// @spec components/infrastructure/backend/process/durable-workflows "Key missing in the workflow worker"
func TestWorkerConfig_Validate_RequiresCodeKeyInProduction(t *testing.T) {
	t.Parallel()

	cfg := validNonLocalWorkerConfig()
	require.NoError(t, cfg.Validate())

	cfg.EmailVerification.CodeKey = ""

	assert.EqualError(t, cfg.Validate(), "required outside local but not set: EMAIL_VERIFICATION_CODE_KEY")
}

// The workflow worker runs the concert searcher, so it needs the Gemini key.
func TestWorkerConfig_Validate_RequiresCredentialsOutsideLocal(t *testing.T) {
	t.Parallel()

	cfg := &WorkerConfig{
		Environment: "development",
		Database: DatabaseConfig{
			Port:                   5432,
			InstanceConnectionName: "project:region:instance",
		},
		Logging:   LoggingConfig{Level: "info", Format: "json"},
		Telemetry: TelemetryConfig{OTLPEndpoint: "otel-collector:4318"},
	}

	err := cfg.Validate()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "GCP_GEMINI_SEARCH_API_KEY")

	// With everything else set, the missing Reply-To address alone stops it.
	cfg.GCP = GCPConfig{ProjectID: "project", GeminiSearchAPIKey: "gemini-key"}
	cfg.IdentityServiceURL = "http://identity:9100"
	cfg.ZitadelDomain = "https://auth.dev.liverty-music.app"
	cfg.VAPID = VAPIDConfig{PublicKey: "vapid-pub", PrivateKey: "vapid-priv"}
	cfg.StripeSecretKey = "sk_test_x"
	cfg.StripeMode = "test"
	assert.EqualError(t, cfg.Validate(), "required when STRIPE_SECRET_KEY is set but not set: "+
		"STRIPE_FOLLOW_PLAN_ARENA_PRICE_ID, STRIPE_FOLLOW_PLAN_BILLING_PORTAL_CONFIGURATION_ID, STRIPE_FOLLOW_PLAN_HALL_PRICE_ID")
	cfg.StripeFollowPlan = validFollowPlanConfig()
	// @spec components/infrastructure/backend/process/durable-workflows "Verification key missing in production"
	// @spec components/infrastructure/backend/process/product-analytics "Internal email domains missing"
	assert.EqualError(t, cfg.Validate(), "required outside local but not set: ANALYTICS_INTERNAL_EMAIL_DOMAINS, EMAIL_VERIFICATION_CODE_KEY, FANARTTV_API_KEY, POSTHOG_PROJECT_API_KEY, "+
		"SERIES_IMAGE_SERVICE_URL, STORAGE_BUCKET, STORAGE_INTERNAL_BUCKET, POSTMARK_REPLY_TO_ADDRESS, POSTMARK_SERVER_TOKEN")

	cfg.Postmark.ReplyToAddress = "support@liverty-music.app"
	cfg.Postmark.ServerToken = "server-token"
	setReceiverSettings(cfg)
	assert.NoError(t, cfg.Validate())
}

// A malformed entry would silently mark nobody, or somebody without a domain.
func TestWorkerConfig_Validate_InternalEmailDomains(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		value   string
		wantErr string
	}{
		{"two domains", "team.example,blackhole.example", ""},
		{"a trailing comma", "team.example,", `ANALYTICS_INTERNAL_EMAIL_DOMAINS: "" is not an email domain`},
		{"a space after the comma", "team.example, blackhole.example", `ANALYTICS_INTERNAL_EMAIL_DOMAINS: " blackhole.example" is not an email domain`},
		{"an address", "someone@team.example", `ANALYTICS_INTERNAL_EMAIL_DOMAINS: "someone@team.example" is not an email domain`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := validNonLocalWorkerConfig()
			cfg.AnalyticsInternalEmailDomains = strings.Split(tt.value, ",")

			err := cfg.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.wantErr)
		})
	}
}

// validIdentityConfig returns an IdentityConfig that passes Validate outside
// local.
func validIdentityConfig() *IdentityConfig {
	return &IdentityConfig{
		Environment:                        "production",
		Logging:                            LoggingConfig{Level: "info", Format: "json"},
		Telemetry:                          TelemetryConfig{OTLPEndpoint: "otel-collector:4318"},
		IssuerURL:                          "https://auth.liverty-music.app",
		ZitadelInternalURL:                 "http://zitadel-api.zitadel.svc.cluster.local:80",
		ZitadelMachineKeyForBackendAppPath: "/secrets/backend-app.json",
		ZitadelMachineKeyForFanPasskeyRecoveryPath:   "/secrets/fan-passkey-recovery.json",
		ZitadelMachineKeyForOrganizerProvisionerPath: "/secrets/organizer-provisioner.json",
		OrganizerConsoleProjectID:                    "organizer-console-project",
		Listeners:                                    IdentityListeners{HealthPort: 8080, WorkflowWorkerPort: 9100, AdminConsoleAPIPort: 9101},
	}
}

func TestIdentityConfig_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(c *IdentityConfig)
		wantErr string // substring; empty means no error
	}{
		{name: "accept a complete configuration", mutate: func(*IdentityConfig) {}},
		{
			name:   "accept no database settings",
			mutate: func(c *IdentityConfig) { c.Environment = "development" },
		},
		{
			name: "reject every missing key at once, even in local",
			mutate: func(c *IdentityConfig) {
				c.Environment = "local"
				c.ZitadelMachineKeyForBackendAppPath = ""
				c.ZitadelMachineKeyForFanPasskeyRecoveryPath = ""
				c.ZitadelMachineKeyForOrganizerProvisionerPath = ""
			},
			wantErr: "ZITADEL_MACHINE_KEY_FOR_BACKEND_APP_PATH, ZITADEL_MACHINE_KEY_FOR_FAN_PASSKEY_RECOVERY_PATH, ZITADEL_MACHINE_KEY_FOR_ORGANIZER_PROVISIONER_PATH",
		},
		{
			name:    "reject a missing issuer",
			mutate:  func(c *IdentityConfig) { c.IssuerURL = "" },
			wantErr: "OIDC_ISSUER_URL",
		},
		{
			name:    "reject a missing telemetry endpoint outside local",
			mutate:  func(c *IdentityConfig) { c.Telemetry.OTLPEndpoint = "" },
			wantErr: "TELEMETRY_OTLP_ENDPOINT",
		},
		{
			name:    "reject a missing internal sign-in service URL outside local",
			mutate:  func(c *IdentityConfig) { c.ZitadelInternalURL = "" },
			wantErr: "ZITADEL_INTERNAL_URL",
		},
		{
			name: "accept no internal sign-in service URL in local",
			mutate: func(c *IdentityConfig) {
				c.Environment = "local"
				c.ZitadelInternalURL = ""
			},
		},
		{
			name:    "reject two listeners on one port",
			mutate:  func(c *IdentityConfig) { c.Listeners.AdminConsoleAPIPort = c.Listeners.WorkflowWorkerPort },
			wantErr: "must be valid and distinct",
		},
		{
			name:    "reject an unknown environment",
			mutate:  func(c *IdentityConfig) { c.Environment = "prod" },
			wantErr: "invalid environment",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := validIdentityConfig()
			tt.mutate(cfg)

			err := cfg.Validate()

			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestArtistHeroMirrorConfig_Validate_RequiresBucketOutsideLocal(t *testing.T) {
	t.Parallel()

	cfg := &ArtistHeroMirrorConfig{
		Environment: "development",
		Database: DatabaseConfig{
			Port:                   5432,
			InstanceConnectionName: "project:region:instance",
		},
		Logging:   LoggingConfig{Level: "info", Format: "json"},
		Telemetry: TelemetryConfig{OTLPEndpoint: "otel-collector:4318"},
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "STORAGE_BUCKET")

	cfg.StorageBucket = "storage"
	assert.NoError(t, cfg.Validate())

	local := &ArtistHeroMirrorConfig{
		Environment: "local",
		Database:    DatabaseConfig{Port: 5432},
		Logging:     LoggingConfig{Level: "info", Format: "json"},
	}
	assert.NoError(t, local.Validate())
}

func TestLoad_MusicCatalogImportConfig(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	t.Setenv("ENVIRONMENT", "local")
	t.Setenv("DATABASE_NAME", "testdb")
	t.Setenv("DATABASE_USER", "testuser")

	t.Run("the markets are required", func(t *testing.T) {
		t.Setenv("MUSIC_CATALOG_MARKETS", "JP:ja")
		require.NoError(t, os.Unsetenv("MUSIC_CATALOG_MARKETS")) // restored by t.Setenv
		_, err := Load[MusicCatalogImportConfig]()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "MUSIC_CATALOG_MARKETS")

		t.Setenv("MUSIC_CATALOG_MARKETS", "")
		cfg, err := Load[MusicCatalogImportConfig]()
		require.NoError(t, err)
		err = cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "MUSIC_CATALOG_MARKETS")
	})

	t.Run("the download site defaults to MetaBrainz", func(t *testing.T) {
		t.Setenv("MUSIC_CATALOG_MARKETS", "JP:ja")
		cfg, err := Load[MusicCatalogImportConfig]()
		require.NoError(t, err)
		assert.Equal(t, "JP:ja", cfg.Markets)
		assert.Equal(t, "https://data.metabrainz.org/pub/musicbrainz/data/fullexport/", cfg.DumpBaseURL)
		assert.NoError(t, cfg.Validate())
	})
}

func TestLoad_ListeningImportConfig(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	t.Setenv("ENVIRONMENT", "local")
	t.Setenv("DATABASE_NAME", "testdb")
	t.Setenv("DATABASE_USER", "testuser")

	cfg, err := Load[ListeningImportConfig]()

	require.NoError(t, err)
	assert.Equal(t, "https://data.metabrainz.org/pub/musicbrainz/listenbrainz/fullexport/", cfg.DumpBaseURL)
	assert.NoError(t, cfg.Validate())
}

// validFollowPlanConfig is a complete follow plan configuration.
func validFollowPlanConfig() StripeFollowPlanConfig {
	return StripeFollowPlanConfig{
		HallPriceID:                  "price_hall",
		ArenaPriceID:                 "price_arena",
		BillingPortalConfigurationID: "bpc_follow_plan",
	}
}

// Both processes that hold a Stripe key, the API servers and the workflow
// worker, refuse one whose mode differs from the declared one.
//
// @spec components/infrastructure/backend/process/payment-mode "Test key where live is declared"
// @spec components/infrastructure/backend/process/payment-mode "Live key where test is declared"
// @spec components/infrastructure/backend/process/payment-mode "Matching key"
// @spec components/infrastructure/backend/process/payment-mode "No declared mode"
// @spec components/infrastructure/backend/process/payment-mode "Unrestricted live key"
// @spec components/infrastructure/backend/process/payment-mode "Restricted live key"
// @spec components/infrastructure/backend/process/payment-mode "Unrestricted test key"
func TestConfig_Validate_StripeMode(t *testing.T) {
	t.Parallel()

	// The part of a key after its prefix, which no error may contain.
	const secret = "51NsecretPART"

	tests := []struct {
		name    string
		key     string
		mode    string
		wantErr string // empty means no error
	}{
		{name: "test key, test declared", key: "sk_test_" + secret, mode: "test"},
		{name: "restricted test key, test declared", key: "rk_test_" + secret, mode: "test"},
		{
			name: "unrestricted live key, live declared", key: "sk_live_" + secret, mode: "live",
			wantErr: "STRIPE_SECRET_KEY is an unrestricted key; live mode requires a restricted key",
		},
		{name: "restricted live key, live declared", key: "rk_live_" + secret, mode: "live"},
		{
			name: "test key, live declared", key: "sk_test_" + secret, mode: "live",
			wantErr: "STRIPE_SECRET_KEY is a test-mode key but STRIPE_MODE declares live",
		},
		{
			name: "live key, test declared", key: "rk_live_" + secret, mode: "test",
			wantErr: "STRIPE_SECRET_KEY is a live-mode key but STRIPE_MODE declares test",
		},
		{
			name: "no mode declared", key: "sk_test_" + secret,
			wantErr: "STRIPE_MODE must be set to test or live",
		},
		{
			name: "unknown mode", key: "sk_test_" + secret, mode: "sandbox",
			wantErr: `invalid STRIPE_MODE: "sandbox"`,
		},
		{
			name: "not a Stripe secret key", key: "pk_test_" + secret, mode: "test",
			wantErr: "STRIPE_SECRET_KEY has the mode of no Stripe key",
		},
	}

	processes := map[string]func(key, mode string) error{
		"api server": func(key, mode string) error {
			cfg := validNonLocalServerConfig(WorkloadFan)
			cfg.Stripe.SecretKey, cfg.Stripe.Mode = key, mode
			return cfg.Validate()
		},
		"workflow worker": func(key, mode string) error {
			cfg := validNonLocalWorkerConfig()
			cfg.StripeSecretKey, cfg.StripeMode = key, mode
			return cfg.Validate()
		},
	}

	for process, validate := range processes {
		for _, tt := range tests {
			t.Run(process+": "+tt.name, func(t *testing.T) {
				t.Parallel()

				err := validate(tt.key, tt.mode)

				if tt.wantErr == "" {
					assert.NoError(t, err)
					return
				}
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.NotContains(t, err.Error(), secret)
			})
		}
	}
}

// Which environment and mode sell paid tiers; what Subscribe does with the
// answer is TestFollowPlanUseCase_Subscribe in internal/usecase.
//
// @spec components/usecase/follow-plan/subscribe "Production in test mode"
// @spec components/usecase/follow-plan/subscribe "Production in live mode"
// @spec components/usecase/follow-plan/subscribe "Another environment in test mode"
func TestServerConfig_SellsPaidFollowPlans(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		environment string
		mode        string
		want        bool
	}{
		{name: "production in test mode", environment: "production", mode: "test", want: false},
		{name: "production in live mode", environment: "production", mode: "live", want: true},
		{name: "development in test mode", environment: "development", mode: "test", want: true},
		{name: "local without a mode", environment: "local", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := &ServerConfig{}
			cfg.Environment, cfg.Stripe.Mode = tt.environment, tt.mode

			assert.Equal(t, tt.want, cfg.SellsPaidFollowPlans())
		})
	}
}

func validSeriesImageProcessorConfig() *SeriesImageProcessorConfig {
	return &SeriesImageProcessorConfig{
		Environment: "production",
		Logging:     LoggingConfig{Level: "info", Format: "json"},
		Telemetry:   TelemetryConfig{OTLPEndpoint: "otel-collector:4317"},
		Listeners:   SeriesImageProcessorListeners{HealthPort: 8080, WorkflowWorkerPort: 9100},
	}
}

func TestSeriesImageProcessorConfig_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(c *SeriesImageProcessorConfig)
		wantErr string
	}{
		{name: "accept a complete configuration", mutate: func(*SeriesImageProcessorConfig) {}},
		{
			name: "accept local without a telemetry endpoint",
			mutate: func(c *SeriesImageProcessorConfig) {
				c.Environment = "local"
				c.Telemetry.OTLPEndpoint = ""
			},
		},
		{
			name:    "reject a missing telemetry endpoint outside local",
			mutate:  func(c *SeriesImageProcessorConfig) { c.Telemetry.OTLPEndpoint = "" },
			wantErr: "TELEMETRY_OTLP_ENDPOINT",
		},
		{
			name:    "reject one port for both listeners",
			mutate:  func(c *SeriesImageProcessorConfig) { c.Listeners.HealthPort = c.Listeners.WorkflowWorkerPort },
			wantErr: "valid and distinct",
		},
		{
			name:    "reject an unknown environment",
			mutate:  func(c *SeriesImageProcessorConfig) { c.Environment = "prod" },
			wantErr: "invalid environment",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := validSeriesImageProcessorConfig()
			tt.mutate(cfg)

			err := cfg.Validate()

			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// The process that decodes uploaded images reads only its own listeners, its
// log and telemetry settings and its name: a database, storage or secret
// setting added to it, or to a struct it embeds, fails here.
func TestSeriesImageProcessorConfig_ReadsNoDatabaseStorageOrSecret(t *testing.T) {
	t.Parallel()

	own := []string{"ENVIRONMENT", "SHUTDOWN_TIMEOUT", "SERVER_HOST", "HEALTH_PORT", "SERIES_IMAGE_WORKFLOW_WORKER_PORT", "SERVER_HANDLER_TIMEOUT",
		"DEBUG_HOST", "DEBUG_PORT", "GOROUTINE_LEAK_SAMPLE_INTERVAL"}
	for _, name := range envconfigNames(reflect.TypeFor[SeriesImageProcessorConfig]()) {
		if strings.HasPrefix(name, "LOGGING_") || strings.HasPrefix(name, "TELEMETRY_") {
			continue
		}
		assert.Contains(t, own, name)
	}
}

// @spec components/infrastructure/fan/api/server/rate-limiting "Custom authenticated rate limit"
func TestLoad_CustomRateLimit(t *testing.T) {
	for k, v := range map[string]string{
		"ENVIRONMENT":           "local",
		"DATABASE_NAME":         "defaultdb",
		"DATABASE_USER":         "defaultuser",
		"GCP_PROJECT_ID":        "test-project",
		"OIDC_ISSUER_URL":       "https://test-issuer.com",
		"FAN_WEB_BASE_URL":      "http://localhost:9000",
		"RATE_LIMIT_AUTH_RPS":   "50",
		"RATE_LIMIT_AUTH_BURST": "100",
	} {
		t.Setenv(k, v)
	}

	cfg, err := Load[ServerConfig]()

	require.NoError(t, err)
	assert.InDelta(t, 50, cfg.Server.RateLimit.AuthRPS, 0)
	assert.Equal(t, 100, cfg.Server.RateLimit.AuthBurst)
}
