package musicbrainzdump_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/music/musicbrainzdump"
)

const (
	dumpID = "20261202-002233"

	mbidYorushika = "11111111-1111-4111-8111-111111111111"
	mbidBeginArea = "22222222-2222-4222-8222-222222222222"
	mbidMerged    = "44444444-4444-4444-8444-444444444444"
	mbidForeign   = "55555555-5555-4555-8555-555555555555"
	mbidOldMerged = "99999999-9999-4999-8999-999999999999"
	mbidVarious   = "89ad4ac3-39f7-470e-963a-56509c546377"
)

// fixtureMembers is a small dump in the order the archive has its members
// (alphabetical): areas Japan > Tokyo > Shibuya, the United States and the
// whole world; ヨルシカ in Shibuya; an artist with only a begin area; a
// special-purpose artist; an artist that absorbed another MBID; a US artist
// with a release in Japan.
func fixtureMembers(sequence string) [][2]string {
	return [][2]string{
		{"TIMESTAMP", "2026-12-02 00:22:33+00\n"},
		{"SCHEMA_SEQUENCE", sequence + "\n"},
		{"mbdump/alternative_release_type", "1\tx\n"},
		{"mbdump/artist", lines(
			pad(19, "1", mbidYorushika, "ヨルシカ", "ヨルシカ", "2017", "5", "\\N", "\\N", "\\N", "\\N", "1", "2002", "\\N", "", "0", "\\N", "f"),
			pad(19, "2", mbidBeginArea, "From Tokyo", "From Tokyo", "1999", "\\N", "\\N", "\\N", "\\N", "\\N", "1", "\\N", "\\N", "a\\tband\\\\x", "0", "\\N", "f", "2001"),
			pad(19, "3", mbidVarious, "Various Artists", "Various Artists", "\\N", "\\N", "\\N", "\\N", "\\N", "\\N", "3", "\\N", "\\N", "add compilations to this artist", "0", "\\N", "f"),
			pad(19, "4", mbidMerged, "Merged Target", "Merged Target", "1990", "\\N", "\\N", "2016", "\\N", "\\N", "2", "222", "\\N", "", "0", "\\N", "t"),
			pad(19, "5", mbidForeign, "Foreign Band", "Foreign Band", "\\N", "\\N", "\\N", "\\N", "\\N", "\\N", "2", "222", "\\N", "", "0", "\\N", "f"),
		)},
		{"mbdump/artist_alias", lines(
			pad(16, "1", "1", "Yorushika", "en", "0", "\\N", "1", "Yorushika", "\\N", "\\N", "\\N", "\\N", "\\N", "\\N", "t", "f"),
			pad(16, "2", "1", "yorushika", "\\N", "0", "\\N", "3", "yorushika", "\\N", "\\N", "\\N", "\\N", "\\N", "\\N", "f", "f"),
			pad(16, "3", "3", "VA", "\\N", "0", "\\N", "\\N", "VA", "\\N", "\\N", "\\N", "\\N", "\\N", "\\N", "f", "f"),
		)},
		{"mbdump/artist_alias_type", lines(
			pad(6, "1", "Artist name"), pad(6, "2", "Legal name"), pad(6, "3", "Search hint"),
		)},
		{"mbdump/artist_credit_name", lines(
			pad(5, "10", "0", "5", "Foreign Band", ""),
			pad(5, "11", "0", "1", "ヨルシカ", " & "),
			pad(5, "11", "1", "4", "Merged Target", ""),
		)},
		{"mbdump/artist_gid_redirect", lines(pad(3, mbidOldMerged, "4", "2020-01-01 00:00:00+00"))},
		{"mbdump/iso_3166_1", lines(pad(2, "107", "JP"), pad(2, "222", "US"), pad(2, "240", "XW"))},
		{"mbdump/l_area_area", lines(
			pad(9, "1", "900", "107", "2001", "0"),
			pad(9, "2", "900", "2001", "2002", "0"),
			pad(9, "3", "901", "107", "2999", "0"), // not a "part of" link
		)},
		{"mbdump/l_artist_url", lines(
			pad(9, "1", "902", "1", "300", "0", "\\N", "0", "", ""),
			pad(9, "2", "903", "1", "302", "0", "\\N", "2", "", ""),
			pad(9, "3", "904", "1", "301", "0", "\\N", "1", "ヨルシカ", ""),
			pad(9, "4", "904", "5", "303", "0", "\\N", "0", "", ""),
		)},
		{"mbdump/link", lines(
			pad(11, "900", "356", "\\N", "\\N", "\\N", "\\N", "\\N", "\\N", "0", "\\N", "f"),
			pad(11, "901", "999", "\\N", "\\N", "\\N", "\\N", "\\N", "\\N", "0", "\\N", "f"),
			pad(11, "902", "352", "\\N", "\\N", "\\N", "\\N", "\\N", "\\N", "0", "\\N", "f"),
			pad(11, "903", "183", "\\N", "\\N", "\\N", "\\N", "\\N", "\\N", "0", "\\N", "t"),
			pad(11, "904", "183", "\\N", "\\N", "\\N", "\\N", "\\N", "\\N", "0", "\\N", "f"),
		)},
		{"mbdump/link_type", lines(
			pad(16, "183", "\\N", "0", "fe33d22f-c3b0-4d68-bd53-a856badf2b15", "artist", "url", "official homepage"),
			pad(16, "352", "\\N", "0", "689870a4-a1e4-4912-b17f-7b2664215698", "artist", "url", "wikidata"),
			pad(16, "356", "\\N", "0", "de7cc874-8b1b-3a05-8272-f3834c968fb7", "area", "area", "part of"),
			pad(16, "999", "\\N", "0", "00000000-0000-4000-8000-000000000000", "area", "area", "other"),
		)},
		{"mbdump/recording", "not a table this release reads\n"},
		{"mbdump/release", lines(
			pad(14, "100", "g1", "Release", "10"),
			pad(14, "101", "g2", "Collab", "11"),
		)},
		{"mbdump/release_country", lines(
			pad(5, "100", "107"),
			pad(5, "100", "240"),
			pad(5, "101", "222"),
		)},
		{"mbdump/url", lines(
			pad(5, "300", "g", "https://www.wikidata.org/wiki/Q1"),
			pad(5, "301", "g", "https://yorushika.jp/"),
			pad(5, "302", "g", "https://old.example/"),
			pad(5, "303", "g", "https://foreign.example/"),
			pad(5, "304", "g", "https://nobody-uses-this.example/"),
		)},
	}
}

// lines joins rows into the text of a table, one row per line.
func lines(rows ...string) string { return strings.Join(rows, "\n") + "\n" }

func byMBID(dump *entity.CatalogDump) map[string]*entity.CatalogArtist {
	m := map[string]*entity.CatalogArtist{}
	for _, a := range dump.Artists {
		m[a.MBID] = a
	}
	return m
}

func TestSource_ReadDump(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	archive := tarBZ2(t, fixtureMembers("31"))
	src := newSource(t, publishing{latest: dumpID, dirs: map[string][]byte{dumpID: archive}}.handler())

	dump, err := src.ReadDump(ctx, dumpID)
	require.NoError(t, err)
	artists := byMBID(dump)

	// @spec components/entity/catalog-artist/read-dump "Artist from a city"
	t.Run("Artist from a city", func(t *testing.T) {
		a := artists[mbidYorushika]
		require.NotNil(t, a)
		require.NotNil(t, a.Country)
		assert.Equal(t, "JP", *a.Country, "Shibuya lies in Tokyo, which lies in Japan")
		assert.Equal(t, &entity.ActivityDate{Year: 2017, Month: 5}, a.Begin)
		assert.Nil(t, a.End)
		assert.False(t, a.ActivityEnded)
	})

	t.Run("Country from the area where the activity began", func(t *testing.T) {
		a := artists[mbidBeginArea]
		require.NotNil(t, a)
		require.NotNil(t, a.Country)
		assert.Equal(t, "JP", *a.Country)
		require.NotNil(t, a.Disambiguation)
		assert.Equal(t, "a\tband\\x", *a.Disambiguation, "COPY escapes are undone")
	})

	t.Run("Ended activity and the United States", func(t *testing.T) {
		a := artists[mbidMerged]
		require.NotNil(t, a)
		assert.True(t, a.ActivityEnded)
		assert.Equal(t, &entity.ActivityDate{Year: 2016}, a.End)
		require.NotNil(t, a.Country)
		assert.Equal(t, "US", *a.Country)
	})

	// @spec components/entity/catalog-artist/read-dump "Artist with aliases and links"
	t.Run("Artist with aliases and links", func(t *testing.T) {
		a := artists[mbidYorushika]
		require.NotNil(t, a)
		assert.Equal(t, []entity.CatalogAlias{
			{Name: "Yorushika", Locale: new("en"), Type: entity.CatalogAliasTypeArtistName, Primary: true},
			{Name: "yorushika", Type: entity.CatalogAliasTypeSearchHint},
		}, a.Aliases)
		assert.True(t, a.HasKnowledgeBaseEntry)
		assert.Equal(t, []entity.OfficialSiteRelation{
			{URL: "https://yorushika.jp/", SourceCredit: "ヨルシカ"},
			{URL: "https://old.example/", Ended: true},
		}, a.OfficialSiteLinks, "in link order, with credit and ended")
	})

	t.Run("Release countries leave out the worldwide release", func(t *testing.T) {
		assert.Equal(t, []string{"JP"}, artists[mbidForeign].ReleaseCountries)
		// Credit 11 names two artists; both get the release's country.
		assert.Equal(t, []string{"US"}, artists[mbidMerged].ReleaseCountries)
		assert.Equal(t, []string{"US"}, artists[mbidYorushika].ReleaseCountries)
		assert.Empty(t, artists[mbidBeginArea].ReleaseCountries)
	})

	// @spec components/entity/catalog-artist/read-dump "Merged MBID"
	t.Run("Merged MBID", func(t *testing.T) {
		assert.Equal(t, []entity.CatalogRedirect{{MergedMBID: mbidOldMerged, MBID: mbidMerged}}, dump.Redirects)
		assert.NotContains(t, artists, mbidOldMerged)
	})

	// @spec components/entity/catalog-artist/read-dump "Special-purpose artist"
	t.Run("Special-purpose artist", func(t *testing.T) {
		assert.NotContains(t, artists, mbidVarious)
		assert.Len(t, dump.Artists, 4)
	})

	t.Run("The dump is named", func(t *testing.T) {
		assert.Equal(t, dumpID, dump.ID)
	})

	// @spec components/entity/catalog-artist/read-dump "New format version"
	t.Run("New format version", func(t *testing.T) {
		newer := tarBZ2(t, fixtureMembers("32"))
		s := newSource(t, publishing{latest: dumpID, dirs: map[string][]byte{dumpID: newer}}.handler())

		_, err := s.ReadDump(ctx, dumpID)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("A table with another number of columns", func(t *testing.T) {
		members := fixtureMembers("31")
		for i, m := range members {
			if m[0] == "mbdump/iso_3166_1" {
				members[i][1] = "107\tJP\textra\n"
			}
		}
		s := newSource(t, publishing{latest: dumpID, dirs: map[string][]byte{dumpID: tarBZ2(t, members)}}.handler())

		_, err := s.ReadDump(ctx, dumpID)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	// @spec components/entity/catalog-artist/read-dump "Corrupted download"
	t.Run("Corrupted download", func(t *testing.T) {
		damaged := append([]byte(nil), archive...)
		damaged[len(damaged)/2] ^= 0xff
		// Serve the damaged bytes under the checksum of the intact archive.
		srvMux := http.NewServeMux()
		srvMux.Handle("/fullexport/{dir}/SHA256SUMS", publishing{latest: dumpID, dirs: map[string][]byte{dumpID: archive}}.handler())
		srvMux.HandleFunc("/fullexport/{dir}/mbdump.tar.bz2", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(damaged) })
		s := newSource(t, srvMux)

		_, err := s.ReadDump(ctx, dumpID)

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})

	// @spec components/entity/catalog-artist/read-dump "Download interrupted"
	t.Run("Download interrupted", func(t *testing.T) {
		srvMux := http.NewServeMux()
		srvMux.Handle("/fullexport/{dir}/SHA256SUMS", publishing{latest: dumpID, dirs: map[string][]byte{dumpID: archive}}.handler())
		srvMux.HandleFunc("/fullexport/{dir}/mbdump.tar.bz2", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000000")
			_, _ = w.Write(archive[:len(archive)/2])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		})
		s := newSource(t, srvMux)

		_, err := s.ReadDump(ctx, dumpID)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

// stallingAt serves the dump's checksum list, and of the archive only the
// first sent bytes: then the connection stays open and nothing more comes.
func stallingAt(archive []byte, sent int) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/fullexport/{dir}/SHA256SUMS", publishing{latest: dumpID, dirs: map[string][]byte{dumpID: archive}}.handler())
	mux.HandleFunc("/fullexport/{dir}/mbdump.tar.bz2", func(w http.ResponseWriter, r *http.Request) {
		if sent > 0 {
			_, _ = w.Write(archive[:sent])
			_ = http.NewResponseController(w).Flush()
		}
		<-r.Context().Done()
	})
	return mux
}

// The clock of these tests is fake: they wait the real limits in no time.
func TestSource_ReadDump_SiteStopsSending(t *testing.T) {
	t.Parallel()
	archive := tarBZ2(t, fixtureMembers("31"))

	for name, sent := range map[string]int{"before the answer": 0, "part way": len(archive) / 2} {
		// @spec components/entity/catalog-artist/read-dump "Download interrupted"
		t.Run("Download interrupted/"+name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				srv := httptest.NewTestServer(t, stallingAt(archive, sent))
				src := musicbrainzdump.NewSource(srv.URL+"/fullexport/", srv.Client(), newLogger(t))
				// Far beyond the limit, as the job's own deadline is.
				ctx, cancel := context.WithTimeout(t.Context(), 4*time.Hour)
				defer cancel()
				start := time.Now()

				_, err := src.ReadDump(ctx, dumpID)

				assert.ErrorIs(t, err, apperr.ErrUnavailable)
				assert.Equal(t, 2*time.Minute, time.Since(start))
			})
		})
	}

	t.Run("a download that keeps sending slowly is read to its end", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.Handle("/fullexport/{dir}/SHA256SUMS", publishing{latest: dumpID, dirs: map[string][]byte{dumpID: archive}}.handler())
			mux.HandleFunc("/fullexport/{dir}/mbdump.tar.bz2", func(w http.ResponseWriter, _ *http.Request) {
				for part := range slices.Chunk(archive, len(archive)/10) {
					time.Sleep(90 * time.Second)
					_, _ = w.Write(part)
					_ = http.NewResponseController(w).Flush()
				}
			})
			srv := httptest.NewTestServer(t, mux)
			src := musicbrainzdump.NewSource(srv.URL+"/fullexport/", srv.Client(), newLogger(t))

			dump, err := src.ReadDump(t.Context(), dumpID)

			require.NoError(t, err)
			assert.Len(t, dump.Artists, 4)
		})
	})

	t.Run("a run asked to stop", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			srv := httptest.NewTestServer(t, stallingAt(archive, len(archive)/2))
			src := musicbrainzdump.NewSource(srv.URL+"/fullexport/", srv.Client(), newLogger(t))
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(time.Minute, cancel)

			_, err := src.ReadDump(ctx, dumpID)

			assert.ErrorIs(t, err, apperr.ErrCanceled)
		})
	})
}
