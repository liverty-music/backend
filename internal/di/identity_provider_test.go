package di_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/infrastructure/identity"
	infrazitadel "github.com/liverty-music/backend/internal/infrastructure/zitadel"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeMachineKey writes a Zitadel machine key JSON with a fresh RSA key and
// returns its path.
func writeMachineKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	data, err := json.Marshal(map[string]string{
		"type":   "serviceaccount",
		"keyId":  "key-1",
		"key":    string(keyPEM),
		"userId": "machine-user",
	})
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "key.json")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

func TestProvideOrganizationRepository(t *testing.T) {
	t.Parallel()
	logger, err := logging.New()
	require.NoError(t, err)

	tests := []struct {
		name string
		cfg  *config.ServerConfig
		want any
	}{
		{
			name: "admin uses the identity service",
			cfg: &config.ServerConfig{
				Environment:        "production",
				Workload:           config.WorkloadAdmin,
				IdentityServiceURL: "http://identity:9101",
			},
			want: &identity.OrganizationClient{},
		},
		{
			name: "local without the identity service uses the no-op",
			cfg:  &config.ServerConfig{Environment: "local"},
			want: &infrazitadel.NoopOrganizationRepository{},
		},
		{
			name: "another workload outside local refuses every call",
			cfg:  &config.ServerConfig{Environment: "production", Workload: config.WorkloadFan},
			want: &infrazitadel.UnavailableOrganizationRepository{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.IsType(t, tt.want, di.ProvideOrganizationRepository(tt.cfg, logger))
		})
	}
}
