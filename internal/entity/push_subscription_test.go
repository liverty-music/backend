package entity_test

import (
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
)

func TestParsePushEndpoint(t *testing.T) {
	t.Parallel()

	valid := []struct {
		name     string
		endpoint string
		want     entity.PushDeviceFamily
	}{
		// @spec components/entity/push-subscription "Push service of a browser"
		{name: "Chrome and Android", endpoint: "https://fcm.googleapis.com/fcm/send/abc123", want: entity.PushDeviceFamilyAndroid},
		// @spec components/entity/push-subscription "Recognised push service"
		{name: "Apple", endpoint: "https://web.push.apple.com/sub/xyz789", want: entity.PushDeviceFamilyApple},
		{name: "Firefox", endpoint: "https://updates.push.services.mozilla.com/wpush/v2/abcdef", want: entity.PushDeviceFamilyFirefox},
		{name: "Windows", endpoint: "https://db5p.notify.windows.com/?token=abc", want: entity.PushDeviceFamilyWindows},
		{name: "host in upper case with a port", endpoint: "https://FCM.googleapis.com:443/fcm/send/abc", want: entity.PushDeviceFamilyAndroid},
	}
	for _, tt := range valid {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			family, err := entity.ParsePushEndpoint(tt.endpoint)

			require.NoError(t, err)
			assert.Equal(t, tt.want, family)
			assert.Equal(t, tt.want, (&entity.PushSubscription{Endpoint: tt.endpoint}).DeviceFamily())
		})
	}

	invalid := []struct {
		name     string
		endpoint string
	}{
		// @spec components/entity/push-subscription "Another host"
		// @spec components/entity/push-subscription "Unrecognised push service"
		{name: "another host", endpoint: "https://push.example.com/sub/123"},
		{name: "a push host in the path", endpoint: "https://example.com/fcm.googleapis.com"},
		{name: "a push host as a prefix", endpoint: "https://fcm.googleapis.com.example.com/x"},
		{name: "a push host as user info", endpoint: "https://fcm.googleapis.com@example.com/x"},
		{name: "a domain that only ends like Apple's", endpoint: "https://evilpush.apple.com/x"},
		// @spec components/entity/push-subscription "Not encrypted"
		{name: "http", endpoint: "http://fcm.googleapis.com/fcm/send/abc123"},
		{name: "empty", endpoint: ""},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := entity.ParsePushEndpoint(tt.endpoint)

			require.ErrorIs(t, err, apperr.ErrInvalidArgument)
			if tt.endpoint != "" {
				assert.NotContains(t, err.Error(), tt.endpoint, "the address identifies a browser")
			}
		})
	}
}
