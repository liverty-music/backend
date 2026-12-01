package entity

import (
	"context"
	"fmt"
	"regexp"
	"slices"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// ArtistHero is the app's own served copy of an artist's best background
// image, in several widths, so a screen can fetch the width that fits it. It
// is made from one image of the image catalog; FanartImageID names it, so a
// different best background makes a different hero.
type ArtistHero struct {
	// ArtistID is the artist the hero shows.
	ArtistID string
	// FanartImageID is the catalog id of the background image the hero was
	// made from: the id the image had in the artist's Fanart when the hero
	// was made, which the artist's images may no longer list.
	FanartImageID string
	// Images are the copies, one per standard width, narrowest first.
	Images []ArtistHeroImage
}

// ArtistHeroImage is one copy of a hero.
type ArtistHeroImage struct {
	// Width is the width the copy is offered at, one of [ArtistHeroWidths].
	// It names the copy; the copy's own pixel width is smaller when the
	// original is narrower (see [ArtistHeroImageSize]).
	Width int
	// Data is the WebP-encoded image.
	Data []byte
}

// Limits of the daily artist-hero-mirror run. They are policy, so they live
// with the entity the run updates.
const (
	// ArtistHeroMirrorMaxArtists is the most artists one daily run acts on;
	// the rest wait for the next run.
	ArtistHeroMirrorMaxArtists = 2000
	// ArtistHeroMirrorMaxConsecutiveFailures stops a run after this many
	// artists fail in a row, treating it as a systemic failure of the image
	// host, the storage or the database.
	ArtistHeroMirrorMaxConsecutiveFailures = 3
)

// ArtistHeroWidths returns the widths a hero is offered at, narrowest first.
func ArtistHeroWidths() []int {
	return []int{640, 960, 1280, 1920}
}

// ArtistHeroImageSize returns the pixel size of the copy offered at width for
// an original of originalWidth by originalHeight pixels. A copy is never
// enlarged: it is the original's own width when that is narrower than width.
// The aspect ratio is kept, with no cropping.
func ArtistHeroImageSize(width, originalWidth, originalHeight int) (w, h int) {
	w = min(width, originalWidth)
	// Round to the nearest pixel; at least one pixel high.
	h = max(1, (originalHeight*w+originalWidth/2)/originalWidth)
	return w, h
}

// fanartImageIDPattern is what a catalog image id must look like to be part
// of an object key and a URL: letters, digits, underscore and hyphen, 1 to 64.
var fanartImageIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// IsValidFanartImageID reports whether id is safe as a catalog image id in a
// hero's object key. The catalog's own ids are numeric strings; anything
// else, coming from an external API, is not trusted into a key.
func IsValidFanartImageID(id string) bool {
	return fanartImageIDPattern.MatchString(id)
}

// NewArtistHero returns a hero of the given images, narrowest first.
func NewArtistHero(artistID, fanartImageID string, images []ArtistHeroImage) *ArtistHero {
	sorted := slices.Clone(images)
	slices.SortStableFunc(sorted, func(a, b ArtistHeroImage) int { return a.Width - b.Width })
	return &ArtistHero{ArtistID: artistID, FanartImageID: fanartImageID, Images: sorted}
}

// Validate checks that the hero can be stored: it names its artist and a safe
// catalog image id, and holds at least one image, each with a positive width
// and some data, no two of the same width.
//
// # Possible errors:
//
//   - InvalidArgument: one of the above does not hold.
func (h *ArtistHero) Validate() error {
	if h.ArtistID == "" {
		return apperr.New(codes.InvalidArgument, "artist hero has no artist id")
	}
	if !IsValidFanartImageID(h.FanartImageID) {
		return apperr.New(codes.InvalidArgument, fmt.Sprintf("artist hero catalog image id %q is not a safe id", h.FanartImageID))
	}
	if len(h.Images) == 0 {
		return apperr.New(codes.InvalidArgument, "artist hero has no images")
	}
	seen := map[int]bool{}
	for _, img := range h.Images {
		if img.Width <= 0 {
			return apperr.New(codes.InvalidArgument, fmt.Sprintf("artist hero image width %d is not positive", img.Width))
		}
		if len(img.Data) == 0 {
			return apperr.New(codes.InvalidArgument, fmt.Sprintf("artist hero image of width %d has no data", img.Width))
		}
		if seen[img.Width] {
			return apperr.New(codes.InvalidArgument, fmt.Sprintf("artist hero has two images of width %d", img.Width))
		}
		seen[img.Width] = true
	}
	return nil
}

// HeroDue reports whether the artist's hero needs work: the artist has a best
// background that is not the image its hero was made from (a hero is to be
// made or replaced), or has a hero and no background at all (the hero is to be
// removed).
func (a *Artist) HeroDue() bool {
	best, ok := a.Fanart.BestBackground()
	if !ok {
		return a.HeroFanartImageID != nil
	}
	return a.HeroFanartImageID == nil || *a.HeroFanartImageID != best.ID
}

// ArtistHeroStore stores and removes the images of a hero in the served
// storage, each at its own address.
type ArtistHeroStore interface {
	// Store serves every image of the hero afterwards, each with a cache
	// lifetime of 1 day, so after Delete no cache keeps an image longer than
	// that. Storing the same hero again succeeds and leaves the same images
	// served.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: the hero is not valid (see [ArtistHero.Validate]),
	//     no image is given or two have the same width. Nothing is stored.
	//   - Unavailable: the storage cannot be reached.
	//   - Internal: any other failure.
	Store(ctx context.Context, hero *ArtistHero) error

	// Delete removes every image of the hero made for the artist from the
	// catalog image, so none is served afterwards except from copies caches
	// already hold. Images that do not exist count as removed. A hero of the
	// same artist made from another catalog image stays.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: artistID is empty or fanartImageID is not a safe id.
	//   - Unavailable: the storage cannot be reached.
	//   - Internal: any other failure.
	Delete(ctx context.Context, artistID, fanartImageID string) error
}

// ArtistHeroSkip says why an original gives no hero for good: asking again
// would not change the answer, so the artist is skipped, not failed.
type ArtistHeroSkip string

const (
	// ArtistHeroSkipNone means the original was fetched.
	ArtistHeroSkipNone ArtistHeroSkip = ""
	// ArtistHeroSkipUnsafeImageID means the catalog image id is not safe to
	// put in an object key.
	ArtistHeroSkipUnsafeImageID ArtistHeroSkip = "unsafe catalog image id"
	// ArtistHeroSkipOtherHost means the original is not on the catalog's own
	// image host.
	ArtistHeroSkipOtherHost ArtistHeroSkip = "original is not on the image catalog's host"
	// ArtistHeroSkipRedirect means the catalog's host answered with a redirect.
	ArtistHeroSkipRedirect ArtistHeroSkip = "the image catalog's host redirected"
	// ArtistHeroSkipGone means the catalog's host answered not found or gone.
	ArtistHeroSkipGone ArtistHeroSkip = "original no longer exists at the image catalog"
	// ArtistHeroSkipTooLarge means the original is larger than the size limit.
	ArtistHeroSkipTooLarge ArtistHeroSkip = "original is larger than the size limit"
	// ArtistHeroSkipUnsafeImage means the original failed a safety check of
	// the image itself (format, edges, pixels).
	ArtistHeroSkipUnsafeImage ArtistHeroSkip = "original failed an image safety check"
)

// ArtistHeroSource fetches the original of a catalog background image.
type ArtistHeroSource interface {
	// FetchOriginal downloads the image at imageURL. It fetches only from the
	// image catalog's own image host, with a time limit, follows no redirect
	// and reads at most 10 MB. An original that cannot be used for good
	// returns no data and the reason as skip, with no error.
	//
	// # Possible errors:
	//
	//   - Unavailable: the host cannot be reached or answers with a status
	//     other than success, a redirect, not found or gone (a refusal or a
	//     rate limit included).
	FetchOriginal(ctx context.Context, imageURL string) (original []byte, skip ArtistHeroSkip, err error)
}

// ArtistHeroRenderer makes the images of a hero from an original.
type ArtistHeroRenderer interface {
	// Render returns one WebP image for each of [ArtistHeroWidths], narrowest
	// first, never enlarged (see [ArtistHeroImageSize]), keeping the aspect
	// ratio, with every embedded metadata removed. The format, the edges and
	// the pixel count are checked before the image is fully decoded.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: the original fails a safety check.
	//   - Internal: any other failure.
	Render(ctx context.Context, original []byte) ([]ArtistHeroImage, error)
}
