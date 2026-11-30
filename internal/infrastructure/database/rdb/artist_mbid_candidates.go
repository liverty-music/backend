package rdb

import (
	"encoding/json"
	"fmt"

	"github.com/liverty-music/backend/internal/entity"
)

// mbidCandidateRecord is the stored form of an entity.CatalogArtist in
// artists.mbid_candidates. The entity carries no struct tags, so the column's
// JSON shape is defined here.
type mbidCandidateRecord struct {
	MBID            string          `json:"mbid"`
	Name            string          `json:"name"`
	Country         *string         `json:"country,omitempty"`
	Begin           *activityRecord `json:"begin,omitempty"`
	End             *activityRecord `json:"end,omitempty"`
	ActivityEnded   bool            `json:"activity_ended"`
	Disambiguation  *string         `json:"disambiguation,omitempty"`
	OfficialSiteURL *string         `json:"official_site_url,omitempty"`
	LocalName       *string         `json:"local_name,omitempty"`
	Description     *string         `json:"description,omitempty"`
}

// activityRecord is the stored form of an entity.ActivityDate.
type activityRecord struct {
	Year  int `json:"year"`
	Month int `json:"month,omitempty"`
	Day   int `json:"day,omitempty"`
}

// encodeMBIDCandidates returns the JSON array stored in
// artists.mbid_candidates for candidates, in order. No candidates is the empty
// array, not NULL: NULL means the artist is not Ambiguous.
func encodeMBIDCandidates(candidates []*entity.CatalogArtist) ([]byte, error) {
	records := make([]mbidCandidateRecord, 0, len(candidates))
	for _, c := range candidates {
		records = append(records, mbidCandidateRecord{
			MBID:            c.MBID,
			Name:            c.Name,
			Country:         c.Country,
			Begin:           toActivityRecord(c.Begin),
			End:             toActivityRecord(c.End),
			ActivityEnded:   c.ActivityEnded,
			Disambiguation:  c.Disambiguation,
			OfficialSiteURL: c.OfficialSiteURL,
			LocalName:       c.LocalName,
			Description:     c.Description,
		})
	}
	b, err := json.Marshal(records)
	if err != nil {
		return nil, fmt.Errorf("encode mbid candidates: %w", err)
	}
	return b, nil
}

// decodeMBIDCandidates reads the JSON array of artists.mbid_candidates. NULL
// (empty input) is nil.
func decodeMBIDCandidates(b []byte) ([]*entity.CatalogArtist, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var records []mbidCandidateRecord
	if err := json.Unmarshal(b, &records); err != nil {
		return nil, fmt.Errorf("decode mbid candidates: %w", err)
	}
	candidates := make([]*entity.CatalogArtist, 0, len(records))
	for _, r := range records {
		candidates = append(candidates, &entity.CatalogArtist{
			MBID:            r.MBID,
			Name:            r.Name,
			Country:         r.Country,
			Begin:           fromActivityRecord(r.Begin),
			End:             fromActivityRecord(r.End),
			ActivityEnded:   r.ActivityEnded,
			Disambiguation:  r.Disambiguation,
			OfficialSiteURL: r.OfficialSiteURL,
			LocalName:       r.LocalName,
			Description:     r.Description,
		})
	}
	return candidates, nil
}

func toActivityRecord(d *entity.ActivityDate) *activityRecord {
	if d == nil {
		return nil
	}
	return &activityRecord{Year: d.Year, Month: d.Month, Day: d.Day}
}

func fromActivityRecord(r *activityRecord) *entity.ActivityDate {
	if r == nil {
		return nil
	}
	return &entity.ActivityDate{Year: r.Year, Month: r.Month, Day: r.Day}
}
