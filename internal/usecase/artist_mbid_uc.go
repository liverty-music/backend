package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// mbidDecision is what decideMBID concluded about an artist's MBID.
type mbidDecision struct {
	// Status is Verified or Ambiguous.
	Status entity.MBIDStatus
	// MBID is the verified MBID: the canonical MBID the catalog returned for
	// the chosen one. Empty when Ambiguous.
	MBID string
	// name, activityEnded and knownNames are the catalog's name (the
	// registered name when the catalog gives none), activity status and known
	// names for MBID.
	Name          string
	ActivityEnded bool
	KnownNames    []string
	// Chosen is the well-known namesake behind MBID, as an Ambiguous artist
	// records it when another artist already holds MBID.
	Chosen *entity.CatalogArtist
	// WellKnown are the well-known namesakes an Ambiguous artist records, in
	// the order a fan is shown them. Empty when no fan can choose.
	WellKnown []*entity.CatalogArtist
	// Candidates are the MBIDs that were compared: the artist's own and its
	// namesakes'. Logged with an Ambiguous decision.
	Candidates []string
	// Reason says why the MBID is Ambiguous.
	Reason string
}

// ambiguous returns the Ambiguous decision recording wellKnown.
func ambiguous(candidates []string, wellKnown []*entity.CatalogArtist, reason string) mbidDecision {
	return mbidDecision{Status: entity.MBIDStatusAmbiguous, Candidates: candidates, WellKnown: wellKnown, Reason: reason}
}

// decideMBID decides the MBID of an artist with the given name and MBID from
// the music catalog's artists of the same name or alias and the knowledge
// base's entries for them (components/usecase/artist/verify-mbid): a
// candidate is well known when the knowledge base has an entry for its MBID.
// With no well-known candidate the artist's own MBID is verified, with exactly
// one that one's MBID is verified, and with several the MBID is ambiguous and
// the well-known ones are recorded for a fan to choose. The artist's own MBID
// is compared in the canonical form the catalog returns for it, so a merged
// MBID is not its own namesake. A verified MBID comes with the catalog's name
// and activity status; an MBID to verify that the catalog does not know makes
// the MBID ambiguous. It stores nothing, and it returns the error of the first
// read that fails, so nothing is decided on partial reads.
func (uc *artistUseCase) decideMBID(ctx context.Context, name, mbid string) (mbidDecision, error) {
	own, canonical, err := uc.canonicalMBID(ctx, mbid)
	if err != nil {
		return mbidDecision{}, err
	}

	namesakes, err := uc.namesakes.ListNamesakes(ctx, name)
	if err != nil {
		return mbidDecision{}, fmt.Errorf("list namesakes of %q: %w", name, err)
	}
	ownEntry, others := splitNamesakes(name, mbid, canonical, own, namesakes)
	candidates := []string{canonical}
	for _, n := range others {
		candidates = append(candidates, n.MBID)
	}

	descriptions, err := uc.describer.DescribeNamesakes(ctx, candidates)
	if err != nil {
		return mbidDecision{}, fmt.Errorf("describe the namesakes of %q: %w", name, err)
	}
	wellKnown, ownWellKnown := wellKnownNamesakes(canonical, ownEntry, others, descriptions)

	var chosen string
	var chosenEntry *entity.CatalogArtist
	catalog := own
	switch {
	case len(wellKnown) == 0:
		chosen, chosenEntry = canonical, ownEntry
	case len(wellKnown) == 1:
		chosenEntry = wellKnown[0]
		chosen = chosenEntry.MBID
		if ownWellKnown {
			chosen = canonical
		} else if catalog, err = uc.catalogArtist(ctx, chosen); err != nil {
			return mbidDecision{}, err
		}
	default:
		return ambiguous(candidates, wellKnown, fmt.Sprintf("%d of the %d artists of the name are well known", len(wellKnown), len(candidates))), nil
	}
	if catalog == nil {
		// An MBID the catalog does not know needs a person: an Unverified
		// artist always comes from the listening service.
		return ambiguous(candidates, wellKnown, "the catalog does not know MBID "+chosen), nil
	}
	decided := verified(catalog, chosen, name, candidates)
	decided.Chosen = chosenEntry
	return decided, nil
}

// splitNamesakes returns the artist's own entry among the namesakes and the
// other namesakes in the catalog's order. The own entry is the namesake the
// search returned for the artist's MBID or its canonical form, under the MBID
// as stored, with the catalog's name and activity status when the catalog
// knows the MBID; without such a namesake it is built from the catalog's
// record, or from the registered name when the catalog does not know the MBID.
func splitNamesakes(name, mbid, canonical string, own *entity.Artist, namesakes []*entity.CatalogArtist) (*entity.CatalogArtist, []*entity.CatalogArtist) {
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
	return ownEntry, others
}

// wellKnownNamesakes returns the candidates the knowledge base described, the
// artist's own first (described under its canonical MBID), each with the
// knowledge base's Japanese name and description, and whether the artist's
// own is among them. The own entry keeps the MBID as stored, which the admin
// console labels as current.
func wellKnownNamesakes(canonical string, ownEntry *entity.CatalogArtist, others []*entity.CatalogArtist, descriptions []*entity.NamesakeDescription) ([]*entity.CatalogArtist, bool) {
	described := make(map[string]*entity.NamesakeDescription, len(descriptions))
	for _, d := range descriptions {
		described[d.MBID] = d
	}
	var wellKnown []*entity.CatalogArtist
	ownWellKnown := described[canonical] != nil
	if ownWellKnown {
		wellKnown = append(wellKnown, withDescription(ownEntry, described[canonical]))
	}
	for _, n := range others {
		if d := described[n.MBID]; d != nil {
			wellKnown = append(wellKnown, withDescription(n, d))
		}
	}
	return wellKnown, ownWellKnown
}

// withDescription returns a copy of the namesake with the knowledge base's
// Japanese name and description.
func withDescription(n *entity.CatalogArtist, d *entity.NamesakeDescription) *entity.CatalogArtist {
	described := *n
	described.LocalName = d.LocalName
	described.Description = d.Description
	return &described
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

// verified is the Verified decision for the catalog's record of the chosen
// MBID, falling back to the chosen MBID and the registered name where the
// record has none.
func verified(catalog *entity.Artist, chosen, name string, candidates []string) mbidDecision {
	decided := mbidDecision{
		Status:        entity.MBIDStatusVerified,
		MBID:          catalog.MBID,
		Name:          catalog.Name,
		ActivityEnded: catalog.ActivityEnded,
		KnownNames:    catalog.KnownNames,
		Candidates:    candidates,
	}
	if decided.MBID == "" {
		decided.MBID = chosen
	}
	if decided.Name == "" {
		decided.Name = name
	}
	return decided
}

// logAmbiguous logs an Ambiguous decision, naming the artist, the compared
// MBIDs and the reason. With recorded namesakes it is the expected outcome for
// a name several well-known artists share, and a fan chooses among them;
// without any, no fan can choose, so it is logged as an error, which alerts an
// admin to set the MBID on the admin console.
func (uc *artistUseCase) logAmbiguous(ctx context.Context, artistID, name, mbid string, d mbidDecision) {
	attrs := []slog.Attr{
		slog.String("artist_id", artistID),
		slog.String("artist_name", name),
		slog.String("mbid", mbid),
		slog.Any("candidate_mbids", d.Candidates),
		slog.Int("recorded_namesakes", len(d.WellKnown)),
		slog.String("reason", d.Reason),
	}
	if len(d.WellKnown) == 0 {
		uc.logger.Error(ctx, "artist MBID is ambiguous with no namesake to choose", nil, attrs...)
		return
	}
	uc.logger.Info(ctx, "artist MBID is ambiguous; a fan chooses among its namesakes", attrs...)
}

// VerifyMBID implements [ArtistUseCase].
func (uc *artistUseCase) VerifyMBID(ctx context.Context, artistID string) error {
	_, err := uc.verifyMBID(ctx, artistID)
	return err
}

// verifyMBID verifies an Unverified artist's MBID and returns the status it
// left the artist in (the artist's own status when it was not Unverified).
func (uc *artistUseCase) verifyMBID(ctx context.Context, artistID string) (entity.MBIDStatus, error) {
	lookup, err := uc.lookUpMBID(ctx, artistID)
	if err != nil {
		return "", err
	}
	if lookup.Decision == nil {
		return lookup.Status, nil
	}
	return uc.storeMBID(ctx, artistID, lookup)
}

// RunVerifyMBID implements [ArtistUseCase].
func (uc *artistUseCase) RunVerifyMBID(ctx context.Context, f Flow, artistID string) error {
	lookup, err := Step(ctx, f, "look up the MBID", func(ctx context.Context) (mbidLookup, error) {
		return uc.lookUpMBID(ctx, artistID)
	})
	if err != nil || lookup.Decision == nil {
		return err
	}
	_, err = Transaction(ctx, f, "store the decision", func(ctx context.Context) (entity.MBIDStatus, error) {
		return uc.storeMBID(ctx, artistID, lookup)
	})
	return err
}

// mbidLookup is what the catalog and the knowledge base said about an
// artist's MBID, recorded between the two steps of [ArtistUseCase.RunVerifyMBID].
type mbidLookup struct {
	// Status is the artist's status before the lookup.
	Status entity.MBIDStatus
	// Name and MBID are the artist's when it was looked up.
	Name string
	MBID string
	// Decision is nil when the artist is not Unverified, so nothing was asked.
	Decision *mbidDecision
}

// lookUpMBID asks the catalog and the knowledge base about an Unverified
// artist, and stores nothing.
func (uc *artistUseCase) lookUpMBID(ctx context.Context, artistID string) (mbidLookup, error) {
	artist, err := uc.artistRepo.Get(ctx, artistID)
	if err != nil {
		return mbidLookup{}, err
	}
	lookup := mbidLookup{Status: artist.MBIDStatus, Name: artist.Name, MBID: artist.MBID}
	if artist.MBIDStatus != entity.MBIDStatusUnverified {
		return lookup, nil
	}
	decision, err := uc.decideMBID(ctx, artist.Name, artist.MBID)
	if err != nil {
		return mbidLookup{}, err
	}
	lookup.Decision = &decision
	return lookup, nil
}

// storeMBID stores the decision of lookup, unless the artist's MBID was
// decided meanwhile, and returns the status it left the artist in.
func (uc *artistUseCase) storeMBID(ctx context.Context, artistID string, lookup mbidLookup) (entity.MBIDStatus, error) {
	decision := *lookup.Decision
	if decision.Status == entity.MBIDStatusVerified {
		stored, err := uc.artistRepo.VerifyMBID(ctx, artistID, lookup.MBID, decision.MBID, decision.Name, decision.ActivityEnded, decision.KnownNames)
		switch {
		case errors.Is(err, apperr.ErrAlreadyExists):
			// The registered artist holding the MBID is the one recorded,
			// under the MBID it holds, so a fan who follows this artist is
			// led to it.
			held := *decision.Chosen
			held.MBID = decision.MBID
			decision = ambiguous(decision.Candidates, []*entity.CatalogArtist{&held}, "another artist holds MBID "+decision.MBID)
		case err != nil:
			return "", err
		case !stored:
			return uc.decidedMeanwhile(ctx, artistID, lookup.MBID)
		default:
			uc.logger.Info(ctx, "artist MBID verified",
				slog.String("artist_id", artistID),
				slog.String("mbid", decision.MBID),
				slog.Bool("corrected", decision.MBID != lookup.MBID),
			)
			return entity.MBIDStatusVerified, nil
		}
	}

	stored, err := uc.artistRepo.MarkMBIDAmbiguous(ctx, artistID, lookup.MBID, decision.WellKnown)
	if err != nil {
		return "", err
	}
	if !stored {
		return uc.decidedMeanwhile(ctx, artistID, lookup.MBID)
	}
	uc.logAmbiguous(ctx, artistID, lookup.Name, lookup.MBID, decision)
	return entity.MBIDStatusAmbiguous, nil
}

// decidedMeanwhile ends a check of the MBID lookedUp whose decision was not
// stored, because an admin or another check decided the artist's MBID during
// the lookups, and returns the artist's status.
func (uc *artistUseCase) decidedMeanwhile(ctx context.Context, artistID, lookedUp string) (entity.MBIDStatus, error) {
	artist, err := uc.artistRepo.Get(ctx, artistID)
	if err != nil {
		return "", err
	}
	uc.logger.Info(ctx, "artist MBID decided during the check; keeping it",
		slog.String("artist_id", artistID),
		slog.String("looked_up_mbid", lookedUp),
		slog.String("mbid", artist.MBID),
		slog.String("mbid_status", string(artist.MBIDStatus)),
	)
	return artist.MBIDStatus, nil
}

// ChooseNamesake implements [ArtistUseCase].
func (uc *artistUseCase) ChooseNamesake(ctx context.Context, artistID, mbid string) (*entity.Artist, error) {
	artist, err := uc.artistRepo.Get(ctx, artistID)
	if err != nil {
		return nil, err
	}
	if artist.MBIDStatus != entity.MBIDStatusAmbiguous {
		return nil, apperr.New(codes.FailedPrecondition, "the artist's MBID is not ambiguous",
			slog.String("artist_id", artistID), slog.String("mbid_status", string(artist.MBIDStatus)))
	}
	i := slices.IndexFunc(artist.MBIDCandidates, func(c *entity.CatalogArtist) bool { return c.MBID == mbid })
	if i < 0 {
		return nil, apperr.New(codes.InvalidArgument, "the MBID is not one of the artist's recorded namesakes",
			slog.String("artist_id", artistID), slog.String("mbid", mbid))
	}

	// Create returns the registered artist that holds the MBID, also the
	// Ambiguous artist itself or one a concurrent choice registered first,
	// and registers the namesake only when none does.
	registered, err := uc.artistRepo.Create(ctx, entity.NewArtistFromNamesake(artist.MBIDCandidates[i]))
	if err != nil {
		return nil, err
	}
	if len(registered) == 0 {
		return nil, apperr.New(codes.Internal, "registering the chosen namesake returned no artist", slog.String("mbid", mbid))
	}
	uc.logger.Info(ctx, "namesake chosen",
		slog.String("artist_id", artistID),
		slog.String("mbid", mbid),
		slog.String("chosen_artist_id", registered[0].ID),
	)
	return registered[0], nil
}

// ListByMBIDStatus implements [ArtistUseCase].
func (uc *artistUseCase) ListByMBIDStatus(ctx context.Context, status entity.MBIDStatus) ([]*entity.Artist, error) {
	return uc.artistRepo.ListByMBIDStatus(ctx, status)
}
