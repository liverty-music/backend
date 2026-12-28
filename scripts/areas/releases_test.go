package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewestCLDR(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		pin  string
		tags []string
		want string
	}{
		{"a point release is newer than its major", "release-49", []string{"release-49-1", "release-49"}, "release-49-1"},
		{"the next major is newer than a point release", "release-49-1", []string{"release-50", "release-49-1"}, "release-50"},
		{"numbers are compared as numbers", "release-49-9", []string{"release-49-10", "release-49-9"}, "release-49-10"},
		{"the pin stays when it is the newest", "release-49-1", []string{"release-49", "release-48-2"}, "release-49-1"},
		{"other tags are ignored", "release-49", []string{"release-50-beta1", "production/2026-10-27-1748z", "release-49"}, "release-49"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := newestCLDR(tt.pin, strings.NewReader(strings.Join(tt.tags, "\n")))

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNewestCLDR_Error(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		pin  string
		tags string
	}{
		{"no numbered release among the tags", "release-49", "release-50-beta1\n"},
		{"no tags", "release-49", ""},
		{"the pin is not a numbered release", "main", "release-49\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := newestCLDR(tt.pin, strings.NewReader(tt.tags))

			assert.Error(t, err)
		})
	}
}

func TestPinnedCLDRIsNumbered(t *testing.T) {
	t.Parallel()

	assert.Regexp(t, cldrNumberedTag, cldrTag)
}
