package usecase

import (
	"context"
	"errors"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
)

// HeroMirrorResult says what MirrorHero did for one artist.
type HeroMirrorResult struct {
	// Made is true when the artist got a hero made from its best background
	// (a first hero or a replacement).
	Made bool
	// Removed is true when the artist's hero was removed without a new one.
	Removed bool
	// Skip is why the artist's best background gave no hero for good (see
	// [entity.ArtistHeroSkip]); empty when it did, or when nothing was tried.
	// A skip is not a failure: asking again would not change the answer.
	Skip entity.ArtistHeroSkip
}

// Acted reports whether MirrorHero changed anything or tried a background.
func (r HeroMirrorResult) Acted() bool {
	return r.Made || r.Removed || r.Skip != entity.ArtistHeroSkipNone
}

// ArtistHeroMirrorUseCase keeps an artist's hero in step with its best
// background image: it makes the hero when the artist has none, replaces it
// when the best background changed, and removes it when the image catalog no
// longer lists its image.
type ArtistHeroMirrorUseCase interface {
	// MirrorHero compares the catalog id of the artist's best
	// artist_background image with its HeroFanartImageID. When they are equal,
	// or the artist has neither, it does nothing. Otherwise, with a best
	// background, it fetches that image's original, renders the hero's images,
	// stores them, deletes the images of the hero the artist had (if any) and
	// last records the new catalog id, so a hero is recorded only after its
	// images are stored and the replaced hero's images are removed.
	//
	// When no new hero can be made (no background, or an original that cannot
	// be used for good), a hero whose catalog id the artist's images no longer
	// list is deleted and its record removed; a hero whose image is still
	// listed stays.
	//
	// An original that is unsafe, on another host, redirected, gone or too
	// large gives a skip, logged, and no error.
	//
	// # Possible errors:
	//
	//   - Unavailable: the image host cannot be reached or refuses (a rate
	//     limit included), or storing, deleting or recording fails with it.
	//   - NotFound: the artist no longer exists.
	//   - Internal: any other failure of a step, returned unchanged.
	MirrorHero(ctx context.Context, artist *entity.Artist) (HeroMirrorResult, error)
}

type artistHeroMirrorUseCase struct {
	artistRepo entity.ArtistRepository
	source     entity.ArtistHeroSource
	renderer   entity.ArtistHeroRenderer
	store      entity.ArtistHeroStore
	logger     *logging.Logger
}

var _ ArtistHeroMirrorUseCase = (*artistHeroMirrorUseCase)(nil)

// NewArtistHeroMirrorUseCase creates the artist hero mirror use case.
func NewArtistHeroMirrorUseCase(
	artistRepo entity.ArtistRepository,
	source entity.ArtistHeroSource,
	renderer entity.ArtistHeroRenderer,
	store entity.ArtistHeroStore,
	logger *logging.Logger,
) ArtistHeroMirrorUseCase {
	return &artistHeroMirrorUseCase{
		artistRepo: artistRepo,
		source:     source,
		renderer:   renderer,
		store:      store,
		logger:     logger,
	}
}

// MirrorHero implements [ArtistHeroMirrorUseCase.MirrorHero].
func (uc *artistHeroMirrorUseCase) MirrorHero(ctx context.Context, artist *entity.Artist) (HeroMirrorResult, error) {
	var res HeroMirrorResult
	if !artist.HeroDue() {
		return res, nil
	}

	if best, ok := artist.Fanart.BestBackground(); ok {
		skip, err := uc.makeHero(ctx, artist, best)
		if err != nil {
			return res, err
		}
		if skip == entity.ArtistHeroSkipNone {
			res.Made = true
			return res, nil
		}
		res.Skip = skip
		uc.logger.Warn(ctx, "artist hero skipped: the best background cannot be used",
			slog.String("artist_id", artist.ID),
			slog.String("fanart_image_id", best.ID),
			slog.String("reason", string(skip)),
		)
	}

	// No new hero: a hero whose image the catalog no longer lists goes too.
	if current := artist.HeroFanartImageID; current != nil && !artist.Fanart.ListsBackground(*current) {
		if err := uc.store.Delete(ctx, artist.ID, *current); err != nil {
			return res, err
		}
		if err := uc.artistRepo.UpdateHero(ctx, artist.ID, nil); err != nil {
			return res, err
		}
		res.Removed = true
	}
	return res, nil
}

// makeHero makes, stores and records the hero from best, deleting the hero the
// artist had. It returns the reason when best cannot be used for good.
func (uc *artistHeroMirrorUseCase) makeHero(ctx context.Context, artist *entity.Artist, best entity.FanartImage) (entity.ArtistHeroSkip, error) {
	// The id goes into an object key and a URL.
	if !entity.IsValidFanartImageID(best.ID) {
		return entity.ArtistHeroSkipUnsafeImageID, nil
	}

	original, skip, err := uc.source.FetchOriginal(ctx, best.URL)
	if err != nil {
		return entity.ArtistHeroSkipNone, err
	}
	if skip != entity.ArtistHeroSkipNone {
		return skip, nil
	}

	images, err := uc.renderer.Render(ctx, original)
	if errors.Is(err, apperr.ErrInvalidArgument) {
		return entity.ArtistHeroSkipUnsafeImage, nil
	}
	if err != nil {
		return entity.ArtistHeroSkipNone, err
	}

	if err := uc.store.Store(ctx, entity.NewArtistHero(artist.ID, best.ID, images)); err != nil {
		return entity.ArtistHeroSkipNone, err
	}
	if current := artist.HeroFanartImageID; current != nil {
		if err := uc.store.Delete(ctx, artist.ID, *current); err != nil {
			return entity.ArtistHeroSkipNone, err
		}
	}
	if err := uc.artistRepo.UpdateHero(ctx, artist.ID, &best.ID); err != nil {
		return entity.ArtistHeroSkipNone, err
	}
	return entity.ArtistHeroSkipNone, nil
}
