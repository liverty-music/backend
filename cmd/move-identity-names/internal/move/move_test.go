package move_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/cmd/move-identity-names/internal/move"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/zitadel"
	"github.com/liverty-music/backend/internal/testutil"
)

// fakeIdentities keeps names as Zitadel does: an overwrite sets all three
// fields of one identity.
type fakeIdentities struct{ names []zitadel.IdentityName }

func (f *fakeIdentities) List(context.Context, string) ([]zitadel.IdentityName, error) {
	return append([]zitadel.IdentityName(nil), f.names...), nil
}

func (f *fakeIdentities) Overwrite(_ context.Context, id, name string) error {
	for i := range f.names {
		if f.names[i].ID == id {
			f.names[i] = zitadel.IdentityName{ID: id, GivenName: name, FamilyName: name, DisplayName: name}
		}
	}
	return nil
}

func identity(id, given, family string) zitadel.IdentityName {
	return zitadel.IdentityName{ID: id, GivenName: given, FamilyName: family, DisplayName: given + " " + family}
}

type fixture struct {
	conn       *pgx.Conn
	identities *fakeIdentities
}

// newFixture stores a User for every identity but "no-user"; fullNames are
// the full names Users already gave.
func newFixture(t *testing.T, fullNames map[string]string, identities ...zitadel.IdentityName) *fixture {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testutil.NewDatabase(t).URL("app"))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close(context.Background())) })
	for _, n := range identities {
		if n.ID == "no-user" {
			continue
		}
		var full *string
		if v, ok := fullNames[n.ID]; ok {
			full = &v
		}
		_, err = conn.Exec(ctx, `INSERT INTO users (id, provider_user_id, email, preferred_language, full_name)
			VALUES ($1, $2, $3, 'ja', $4)`, entity.NewID(), n.ID, n.ID+"@example.com", full)
		require.NoError(t, err)
	}
	return &fixture{conn: conn, identities: &fakeIdentities{names: identities}}
}

func (f *fixture) do(t *testing.T, run move.Run, dryRun bool) string {
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, move.Do(context.Background(), run, dryRun, "org", f.identities, f.conn, &out))
	return out.String()
}

func (f *fixture) fullName(t *testing.T, id string) *string {
	t.Helper()
	var name *string
	require.NoError(t, f.conn.QueryRow(context.Background(), `SELECT full_name FROM users WHERE provider_user_id = $1`, id).Scan(&name))
	return name
}

func (f *fixture) name(id string) zitadel.IdentityName {
	for _, n := range f.identities.names {
		if n.ID == id {
			return n
		}
	}
	return zitadel.IdentityName{}
}

func TestDo(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("あ", 200)
	cases := []zitadel.IdentityName{
		identity("japanese", "花子", "山田"),
		identity("latin", "Zoë", "O'Brien"),
		identity("given-already", "太郎", "佐藤"),
		identity("given-already-unusable", long, long),
		identity("blank", " ", "　"),
		identity("too-long", long, long),
		identity("placeholder", "Fan", "Fan"),
		identity("no-user", "次郎", "鈴木"),
	}
	f := newFixture(t, map[string]string{"given-already": "佐藤 タロウ", "given-already-unusable": "高橋 一郎"}, cases...)

	before := append([]zitadel.IdentityName(nil), f.identities.names...)
	dry := f.do(t, move.Copy, true)
	assert.Contains(t, dry, "full name copied: 2")
	assert.Nil(t, f.fullName(t, "japanese"), "a dry run writes nothing")

	copied := f.do(t, move.Copy, false)

	assert.Equal(t, new("山田 花子"), f.fullName(t, "japanese"))
	assert.Equal(t, new("Zoë O'Brien"), f.fullName(t, "latin"), "given name first for Latin letters")
	assert.Equal(t, new("佐藤 タロウ"), f.fullName(t, "given-already"), "a full name already given is kept")
	assert.Equal(t, new("高橋 一郎"), f.fullName(t, "given-already-unusable"))
	assert.Nil(t, f.fullName(t, "blank"))
	assert.Nil(t, f.fullName(t, "too-long"))
	assert.Nil(t, f.fullName(t, "placeholder"), "no full name Fan Fan")
	assert.Equal(t, before, f.identities.names, "the copy run changes no identity")
	for _, line := range []string{
		"full name copied: 2", "User already has a full name: 2", "unusable typed name, left as it is: 2",
		"identity already holds the placeholder: 1", "identity without a User: 1",
	} {
		assert.Contains(t, copied, line)
	}

	again := f.do(t, move.Copy, false)
	assert.Contains(t, again, "User already has a full name: 4", "a second run copies nothing")
	assert.NotContains(t, again, "full name copied")

	overwritten := f.do(t, move.Overwrite, false)

	placeholder := func(id string) zitadel.IdentityName {
		return zitadel.IdentityName{ID: id, GivenName: "Fan", FamilyName: "Fan", DisplayName: "Fan"}
	}
	for _, id := range []string{"japanese", "latin", "given-already", "given-already-unusable"} {
		assert.Equal(t, placeholder(id), f.name(id))
	}
	for _, id := range []string{"blank", "too-long", "no-user"} {
		assert.Contains(t, before, f.name(id), "an identity whose User has no full name keeps the only copy: %s", id)
	}
	assert.Contains(t, overwritten, "identity overwritten: 4")

	second := f.do(t, move.Overwrite, false)
	assert.NotContains(t, second, "identity overwritten", "a second run overwrites nothing")

	for _, output := range []string{dry, copied, again, overwritten, second} {
		for _, n := range cases {
			for _, value := range []string{n.GivenName, n.FamilyName} {
				if value != "Fan" && strings.TrimSpace(value) != "" {
					assert.NotContains(t, output, value, "no name is printed")
				}
			}
		}
		assert.NotContains(t, output, "タロウ")
		assert.NotContains(t, output, "一郎")
	}
}

func TestFullName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		given, family, want string
		ok                  bool
	}{
		{"花子", "山田", "山田 花子", true},
		{"Hanako", "Yamada", "Hanako Yamada", true},
		{"Hanako", "山田", "山田 Hanako", true},
		{" 花子 ", "", "花子", true},
		{"", " ", "", false},
		{strings.Repeat("a", 100), strings.Repeat("b", 100), "", false},
	}
	for _, tt := range tests {
		got, ok := move.FullName(tt.given, tt.family)

		assert.Equal(t, tt.ok, ok, "%q %q", tt.given, tt.family)
		assert.Equal(t, tt.want, got)
	}
}
