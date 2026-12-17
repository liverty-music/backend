package rdb_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

// Area rules live in the constraints of areas and area_memberships and in the
// generated reference data. The test database holds both, so each invalid case
// writes a row and expects the constraint that states the rule.

// assertViolates runs sql and requires the named constraint to reject it.
func assertViolates(t *testing.T, db *rdb.Database, constraint, sql string) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(), sql)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr, sql)
	assert.Equal(t, constraint, pgErr.ConstraintName, sql)
}

func listedAreas(t *testing.T, db *rdb.Database, country string) map[string]*entity.Area {
	t.Helper()
	got, err := rdb.NewAreaRepository(db).ListByCountry(context.Background(), country)
	require.NoError(t, err)
	byCode := map[string]*entity.Area{}
	for _, a := range append(got.Areas, got.Regions...) {
		byCode[a.Code] = a
	}
	return byCode
}

func TestAreasSchema_Code(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("Subdivision code", func(t *testing.T) {
		// @spec components/entity/area "Subdivision code"
		a := listedAreas(t, db, "US")["US-CA"]
		require.NotNil(t, a)
		assert.Equal(t, entity.AreaKindSubdivision, a.Kind)
		assert.Equal(t, "US", a.CountryCode)
	})
	t.Run("Country code as an Area", func(t *testing.T) {
		// @spec components/entity/area "Country code as an Area"
		a := listedAreas(t, db, "MO")["MO"]
		require.NotNil(t, a)
		assert.Equal(t, entity.AreaKindCountry, a.Kind)
		assert.Equal(t, "MO", a.CountryCode)
	})
	t.Run("Region code too short", func(t *testing.T) {
		// @spec components/entity/area "Region code too short"
		assertViolates(t, db, "chk_areas_code",
			`INSERT INTO areas (code, kind, country_code, name_en) VALUES ('JP-KAN', 'region', 'JP', 'Kan')`)
	})
	t.Run("Region code that is a subdivision code", func(t *testing.T) {
		assertViolates(t, db, "chk_areas_code",
			`INSERT INTO areas (code, kind, country_code, name_en) VALUES ('JP-99', 'region', 'JP', 'Ninety-nine')`)
	})
	t.Run("Code of another country", func(t *testing.T) {
		// @spec components/entity/area "Code of another country"
		assertViolates(t, db, "chk_areas_country",
			`INSERT INTO areas (code, kind, country_code, name_en) VALUES ('KR-99', 'subdivision', 'JP', 'Elsewhere')`)
	})
}

func TestAreasSchema_Region(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("Prefecture in its region", func(t *testing.T) {
		// @spec components/entity/area "Prefecture in its region"
		tokyo := listedAreas(t, db, "JP")["JP-13"]
		require.NotNil(t, tokyo)
		assert.Contains(t, tokyo.RegionCodes, "JP-KANTO")
		assert.True(t, tokyo.IsFirstLevel())
		assert.Nil(t, tokyo.ParentCode)
	})
	t.Run("Lower-level Area in a region", func(t *testing.T) {
		// @spec components/entity/area "Lower-level Area in a region"
		// A region of FR-33's own country, so only the level is wrong.
		_, err := db.Pool.Exec(context.Background(),
			`INSERT INTO areas (code, kind, country_code, name_en) VALUES ('FR-TEST', 'region', 'FR', 'Test region')`)
		require.NoError(t, err)
		assertViolates(t, db, "fk_area_memberships_member",
			`INSERT INTO area_memberships (region_code, member_code) VALUES ('FR-TEST', 'FR-33')`)
	})
	t.Run("Area of another country in a region", func(t *testing.T) {
		// @spec components/entity/area "Area of another country in a region"
		assertViolates(t, db, "chk_area_memberships_country",
			`INSERT INTO area_memberships (region_code, member_code) VALUES ('JP-KANTO', 'KR-11')`)
	})
	t.Run("Region with a parent", func(t *testing.T) {
		// @spec components/entity/area "Region with a parent"
		assertViolates(t, db, "chk_areas_region",
			`UPDATE areas SET parent_code = 'JP-13' WHERE code = 'JP-KANTO'`)
		assertViolates(t, db, "chk_areas_region",
			`UPDATE areas SET replaced_by_code = 'JP-13' WHERE code = 'JP-KANTO'`)
	})
}

func TestAreasSchema_TimeZone(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("Country with one zone", func(t *testing.T) {
		// @spec components/entity/area "Country with one zone"
		tokyo := listedAreas(t, db, "JP")["JP-13"]
		require.NotNil(t, tokyo)
		assert.Equal(t, new("Asia/Tokyo"), tokyo.TimeZone)

		var without []string
		require.NoError(t, db.Pool.QueryRow(context.Background(), `
			SELECT COALESCE(array_agg(a.code), '{}') FROM areas a
			JOIN (SELECT country_code FROM country_time_zones GROUP BY country_code HAVING count(*) = 1) one
			  USING (country_code)
			WHERE a.kind <> 'region' AND a.time_zone IS NULL`).Scan(&without))
		assert.Empty(t, without, "every Area of a one-zone country has a zone")
	})
	t.Run("State wholly in one zone", func(t *testing.T) {
		// @spec components/entity/area "State wholly in one zone"
		california := listedAreas(t, db, "US")["US-CA"]
		require.NotNil(t, california)
		assert.Equal(t, new("America/Los_Angeles"), california.TimeZone)
	})
	t.Run("State across two zones", func(t *testing.T) {
		// @spec components/entity/area "State across two zones"
		texas := listedAreas(t, db, "US")["US-TX"]
		require.NotNil(t, texas)
		assert.Nil(t, texas.TimeZone)
	})
	t.Run("Zone of another country", func(t *testing.T) {
		// @spec components/entity/area "Zone of another country"
		assertViolates(t, db, "fk_areas_time_zone",
			`UPDATE areas SET time_zone = 'Asia/Tokyo' WHERE code = 'KR-11'`)
	})
}

func TestAreasSchema_ReferencePoint(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("Prefecture from the former table", func(t *testing.T) {
		// @spec components/entity/area "Prefecture from the former table"
		fukuoka := listedAreas(t, db, "JP")["JP-40"]
		require.NotNil(t, fukuoka)
		require.NotNil(t, fukuoka.ReferencePoint)
		assert.Equal(t, new(entity.ReferencePointLegacy), fukuoka.ReferencePointSource)
	})
	t.Run("Point without a source", func(t *testing.T) {
		// @spec components/entity/area "Point without a source"
		assertViolates(t, db, "chk_areas_reference_point",
			`INSERT INTO areas (code, kind, country_code, name_en, reference_latitude, reference_longitude)
			 VALUES ('XA-1', 'subdivision', 'XA', 'No source', 33.6, 130.4)`)
	})
	t.Run("No point known", func(t *testing.T) {
		// @spec components/entity/area "No point known"
		_, err := db.Pool.Exec(context.Background(),
			`INSERT INTO areas (code, kind, country_code, name_en) VALUES ('XA-2', 'subdivision', 'XA', 'No point')`)
		require.NoError(t, err)
		a := listedAreas(t, db, "XA")["XA-2"]
		require.NotNil(t, a)
		assert.Nil(t, a.ReferencePoint)
		assert.Nil(t, a.ReferencePointSource)
	})
}
