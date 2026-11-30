package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
)

// mbidDecision is what decideMBID concluded about an artist's MBID.
type mbidDecision struct {
	// status is Verified or Ambiguous.
	status entity.MBIDStatus
	// mbid is the verified MBID: the canonical MBID the catalog returned for
	// the chosen one. Empty when Ambiguous.
	mbid string
	// name, activityEnded and knownNames are the catalog's name (the
	// registered name when the catalog gives none), activity status and known
	// names for mbid.
	name          string
	activityEnded bool
	knownNames    []string
	// candidates are the MBIDs that were compared: the artist's own and its
	// namesakes'. Logged with an Ambiguous decision.
	candidates []string
	// compared are the catalog artists behind candidates, the artist's own
	// first, each with the official homepage read for it. An Ambiguous
	// artist keeps them for the admin console.
	compared []*entity.CatalogArtist
	// reason says why the MBID is Ambiguous.
	reason string
}

// ambiguous returns the Ambiguous decision for the given candidates.
func ambiguous(candidates []string, compared []*entity.CatalogArtist, reason string) mbidDecision {
	return mbidDecision{status: entity.MBIDStatusAmbiguous, candidates: candidates, compared: compared, reason: reason}
}

// decideMBID decides the MBID of an artist with the given name and MBID from
// the music catalog's artists of the same name (components/usecase/artist/
// verify-mbid): with no other namesake the MBID is verified; otherwise the one
// candidate (its own MBID included) with an official homepage is verified,
// and with none or several the MBID is ambiguous. The artist's own MBID is
// compared in the canonical form the catalog returns for it, so a merged MBID
// is not its own namesake. A verified MBID comes with the catalog's name and
// activity status; an MBID to verify that the catalog does not know makes the
// MBID ambiguous. It stores nothing, and it returns
// the error of the first catalog read that fails, so nothing is decided on
// partial reads.
func (uc *artistUseCase) decideMBID(ctx context.Context, name, mbid string) (mbidDecision, error) {
	own, canonical, err := uc.canonicalMBID(ctx, mbid)
	if err != nil {
		return mbidDecision{}, err
	}

	namesakes, err := uc.namesakes.ListNamesakes(ctx, name)
	if err != nil {
		return mbidDecision{}, fmt.Errorf("list namesakes of %q: %w", name, err)
	}
	candidates := []string{canonical}
	for _, n := range namesakes {
		if n.MBID != canonical && n.MBID != mbid {
			candidates = append(candidates, n.MBID)
		}
	}

	var sites map[string]string
	if len(candidates) > 1 {
		if sites, err = uc.readOfficialSites(ctx, candidates); err != nil {
			return mbidDecision{}, err
		}
	}
	compared := comparedArtists(name, mbid, canonical, own, namesakes, sites)

	chosen := canonical
	catalog := own
	if len(candidates) > 1 {
		withSite := candidatesWithSite(candidates, sites)
		if len(withSite) != 1 {
			return ambiguous(candidates, compared, fmt.Sprintf("%d of the %d artists of the name have an official homepage", len(withSite), len(candidates))), nil
		}
		chosen = withSite[0]
		if chosen != canonical {
			if catalog, err = uc.catalogArtist(ctx, chosen); err != nil {
				return mbidDecision{}, err
			}
		}
	}
	if catalog == nil {
		// An MBID the catalog does not know needs a person: an Unverified
		// artist always comes from the listening service.
		return ambiguous(candidates, compared, "the catalog does not know MBID "+chosen), nil
	}
	return verified(catalog, chosen, name, candidates, compared), nil
}

// canonicalMBID reads the artist's own MBID from the catalog. The catalog
// answers a merged MBID with the surviving artist, and its name search lists
// only the survivor, so the own MBID is compared in that canonical form: the
// survivor is the artist itself, not a namesake. own is nil, and canonical the
// given MBID, when the catalog does not know it.
func (uc *artistUseCase) canonicalMBID(ctx context.Context, mbid string) (own *entity.Artist, canonical string, err error) {
	own, err = uc.catalogArtist(ctx, mbid)
	if err != nil {
		return nil, "", err
	}
	if own != nil && own.MBID != "" {
		return own, own.MBID, nil
	}
	return own, mbid, nil
}

// catalogArtist reads an MBID from the catalog, or returns nil when the
// catalog does not know it.
func (uc *artistUseCase) catalogArtist(ctx context.Context, mbid string) (*entity.Artist, error) {
	artist, err := uc.idManager.GetArtist(ctx, mbid)
	switch {
	case errors.Is(err, apperr.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("get artist %s from the catalog: %w", mbid, err)
	}
	return artist, nil
}

// readOfficialSites reads the official homepage the catalog records for each
// candidate and returns them by MBID ("" for a candidate with none).
func (uc *artistUseCase) readOfficialSites(ctx context.Context, candidates []string) (map[string]string, error) {
	sites := make(map[string]string, len(candidates))
	for _, candidate := range candidates {
		site, err := officialSiteOf(ctx, uc.officialSites, candidate)
		if err != nil {
			return nil, err
		}
		sites[candidate] = site
	}
	return sites, nil
}

// candidatesWithSite returns the candidates that have an official homepage in
// sites, in order.
func candidatesWithSite(candidates []string, sites map[string]string) []string {
	var withSite []string
	for _, candidate := range candidates {
		if sites[candidate] != "" {
			withSite = append(withSite, candidate)
		}
	}
	return withSite
}

// comparedArtists returns the catalog artists a decision compared, for an
// Ambiguous artist to keep: the artist's own MBID first, as stored (so the
// admin console can label it Current also when the catalog merged it into
// another MBID), then its other namesakes in the catalog's order, each with its official homepage from
// sites (none where it was not read). The own entry takes the namesake search's
// details when the search found it, and the catalog's name and activity status
// when the catalog knows it, else the registered name.
func comparedArtists(name, mbid, canonical string, own *entity.Artist, namesakes []*entity.CatalogArtist, sites map[string]string) []*entity.CatalogArtist {
	var ownEntry *entity.CatalogArtist
	others := make([]*entity.CatalogArtist, 0, len(namesakes))
	for _, n := range namesakes {
		switch {
		case n.MBID != canonical && n.MBID != mbid:
			others = append(others, n)
		case ownEntry == nil:
			found := *n
			ownEntry = &found
		}
	}
	if ownEntry == nil {
		ownEntry = &entity.CatalogArtist{Name: name}
		if own != nil && own.Name != "" {
			ownEntry.Name = own.Name
		}
	}
	ownEntry.MBID = mbid
	if own != nil {
		ownEntry.ActivityEnded = own.ActivityEnded
	}
	ownEntry.OfficialSiteURL = nonEmptyURL(sites[canonical])

	compared := make([]*entity.CatalogArtist, 0, len(others)+1)
	compared = append(compared, ownEntry)
	for _, n := range others {
		other := *n
		other.OfficialSiteURL = nonEmptyURL(sites[n.MBID])
		compared = append(compared, &other)
	}
	return compared
}

// nonEmptyURL returns a pointer to url, or nil when it is empty.
func nonEmptyURL(url string) *string {
	if url == "" {
		return nil
	}
	return &url
}

// verified is the Verified decision for the catalog's record of the chosen
// MBID, falling back to the chosen MBID and the registered name where the
// record has none.
func verified(catalog *entity.Artist, chosen, name string, candidates []string, compared []*entity.CatalogArtist) mbidDecision {
	decided := mbidDecision{
		status:        entity.MBIDStatusVerified,
		mbid:          catalog.MBID,
		name:          catalog.Name,
		activityEnded: catalog.ActivityEnded,
		knownNames:    catalog.KnownNames,
		candidates:    candidates,
		compared:      compared,
	}
	if decided.mbid == "" {
		decided.mbid = chosen
	}
	if decided.name == "" {
		decided.name = name
	}
	return decided
}

// officialSiteOf returns the official homepage the catalog records for the
// MBID, chosen with entity.SelectOfficialSite, or "" when it has none or does
// not know the MBID.
func officialSiteOf(ctx context.Context, catalog entity.OfficialSiteCatalog, mbid string) (string, error) {
	rels, err := catalog.ListOfficialSiteRelations(ctx, mbid)
	switch {
	case errors.Is(err, apperr.ErrNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("list official site relations of %s: %w", mbid, err)
	}
	return entity.SelectOfficialSite(*rels), nil
}

// logAmbiguous logs an Ambiguous decision as an error, which alerts the
// owner, naming the artist, the compared MBIDs and the reason.
func (uc *artistUseCase) logAmbiguous(ctx context.Context, artistID, name string, d mbidDecision) {
	uc.logger.Error(ctx, "artist MBID is ambiguous", nil,
		slog.String("artist_id", artistID),
		slog.String("artist_name", name),
		slog.Any("candidate_mbids", d.candidates),
		slog.String("reason", d.reason),
	)
}

// VerifyMBID implements [ArtistUseCase].
func (uc *artistUseCase) VerifyMBID(ctx context.Context, artistID string) error {
	_, err := uc.verifyMBID(ctx, artistID)
	return err
}

// verifyMBID verifies an Unverified artist's MBID and returns the status it
// left the artist in (the artist's own status when it was not Unverified).
func (uc *artistUseCase) verifyMBID(ctx context.Context, artistID string) (entity.MBIDStatus, error) {
	artist, err := uc.artistRepo.Get(ctx, artistID)
	if err != nil {
		return "", err
	}
	if artist.MBIDStatus != entity.MBIDStatusUnverified {
		return artist.MBIDStatus, nil
	}

	decision, err := uc.decideMBID(ctx, artist.Name, artist.MBID)
	if err != nil {
		return "", err
	}
	if decision.status == entity.MBIDStatusVerified {
		err := uc.artistRepo.UpdateMBID(ctx, artistID, decision.mbid, decision.name, decision.activityEnded, decision.knownNames)
		switch {
		case errors.Is(err, apperr.ErrAlreadyExists):
			decision = ambiguous(decision.candidates, decision.compared, "another artist holds MBID "+decision.mbid)
		case err != nil:
			return "", err
		default:
			uc.logger.Info(ctx, "artist MBID verified",
				slog.String("artist_id", artistID),
				slog.String("mbid", decision.mbid),
				slog.Bool("corrected", decision.mbid != artist.MBID),
			)
			return entity.MBIDStatusVerified, nil
		}
	}

	if err := uc.artistRepo.MarkMBIDAmbiguous(ctx, artistID, decision.compared); err != nil {
		return "", err
	}
	uc.logAmbiguous(ctx, artistID, artist.Name, decision)
	return entity.MBIDStatusAmbiguous, nil
}

// ListByMBIDStatus implements [ArtistUseCase].
func (uc *artistUseCase) ListByMBIDStatus(ctx context.Context, status entity.MBIDStatus) ([]*entity.Artist, error) {
	return uc.artistRepo.ListByMBIDStatus(ctx, status)
}
