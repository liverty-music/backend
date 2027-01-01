package di

import "time"

// servesNoCalls is the call timeout of the use cases in a process that answers
// no calls (the workflow worker and the jobs). Nothing there calls what has one.
const servesNoCalls time.Duration = 0

// The limits of the use cases in a process that does not call what they limit.
const (
	// noFirstFollowSearches is for a process that never calls
	// SearchNewConcertsOnFirstFollow.
	noFirstFollowSearches = 0
	// registersNoMatches is for a process that calls neither
	// ArtistUseCase.Search nor ArtistUseCase.ListSimilar.
	registersNoMatches = 0
	// storesNoSubscriptions is for a process that never calls
	// PushSubscriptionRepository.Create.
	storesNoSubscriptions = 0
)
