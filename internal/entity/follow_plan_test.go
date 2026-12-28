package entity_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
)

func TestFollowPlanTier_Table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		// @spec components/entity/follow-plan "LiveHouse"
		// @spec components/entity/follow-plan "Hall"
		// @spec components/entity/follow-plan "Arena"
		name  string
		tier  entity.FollowPlanTier
		limit int
		price int64
		paid  bool
	}{
		{name: "LiveHouse", tier: entity.FollowPlanTierLiveHouse, limit: 30, price: 0, paid: false},
		{name: "Hall", tier: entity.FollowPlanTierHall, limit: 50, price: 300, paid: true},
		{name: "Arena", tier: entity.FollowPlanTierArena, limit: 100, price: 700, paid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.True(t, tt.tier.IsValid())
			assert.Equal(t, tt.limit, tt.tier.FollowLimit())
			assert.Equal(t, tt.price, tt.tier.MonthlyPrice())
			assert.Equal(t, tt.paid, tt.tier.IsPaid())
		})
	}

	assert.True(t, entity.FollowPlanTierLiveHouse.IsSmallerThan(entity.FollowPlanTierHall))
	assert.True(t, entity.FollowPlanTierHall.IsSmallerThan(entity.FollowPlanTierArena))
	assert.False(t, entity.FollowPlanTierArena.IsSmallerThan(entity.FollowPlanTierHall))
	assert.False(t, entity.FollowPlanTier("unlimited").IsValid())
}

// @spec components/entity/follow-plan "Fan who never paid"
func TestNewFollowPlan(t *testing.T) {
	t.Parallel()

	plan := entity.NewFollowPlan("user-1")

	assert.Equal(t, entity.FollowPlanTierLiveHouse, plan.Tier)
	assert.Equal(t, 30, plan.Tier.FollowLimit())
	assert.Equal(t, entity.FollowPlanStatusActive, plan.Status)
	assert.Nil(t, plan.NextTier)
	assert.Nil(t, plan.PeriodEndTime)
	assert.Empty(t, plan.KeptArtistIDs)
	assert.Nil(t, plan.ProviderCustomerID)
	assert.Nil(t, plan.ProviderSubscriptionID)
}

func TestFollowPlan_BillingPageAvailable(t *testing.T) {
	t.Parallel()

	customer, subscription := "cus_1", "sub_1"
	tests := []struct {
		name string
		plan *entity.FollowPlan
		want bool
	}{
		// @spec components/entity/follow-plan "Fan at Hall"
		{"at Hall", &entity.FollowPlan{Tier: entity.FollowPlanTierHall, ProviderCustomerID: &customer, ProviderSubscriptionID: &subscription}, true},
		// @spec components/entity/follow-plan "Back on LiveHouse"
		// @spec components/entity/follow-plan "Fan who left before the first payment completed"
		{"at LiveHouse with a provider customer", &entity.FollowPlan{Tier: entity.FollowPlanTierLiveHouse, ProviderCustomerID: &customer}, true},
		// @spec components/entity/follow-plan "Fan who has no FollowPlan"
		{"no FollowPlan", entity.NewFollowPlan("user-1"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.plan.BillingPageAvailable())
		})
	}
}

func TestFollowPlanTier_MayFollowOneMore(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		count int
		want  bool
	}{
		// @spec components/entity/follow-plan "Below the limit"
		{name: "Below the limit", count: 29, want: true},
		// @spec components/entity/follow-plan "At the limit"
		{name: "At the limit", count: 30, want: false},
		// @spec components/entity/follow-plan "Above the limit"
		{name: "Above the limit", count: 67, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, entity.FollowPlanTierLiveHouse.MayFollowOneMore(tt.count))
		})
	}
}

// follows makes n Follows with ids prefix-00..., each a minute later than the
// one before, all at hype.
func follows(prefix string, n int, hype entity.Hype, start time.Time) []*entity.FollowedArtist {
	out := make([]*entity.FollowedArtist, n)
	for i := range n {
		out[i] = &entity.FollowedArtist{
			UserID:     "user-1",
			Artist:     &entity.Artist{ID: fmt.Sprintf("%s-%02d", prefix, i)},
			Hype:       hype,
			CreateTime: start.Add(time.Duration(i) * time.Minute),
		}
	}
	return out
}

func ids(fs []*entity.FollowedArtist) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Artist.ID
	}
	return out
}

func TestKeptFollows(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	// @spec components/entity/follow-plan "Picks kept first"
	t.Run("Picks kept first", func(t *testing.T) {
		t.Parallel()
		watch := follows("watch", 10, entity.HypeWatch, start)
		away := follows("away", 35, entity.HypeAway, start)
		all := append(append([]*entity.FollowedArtist{}, watch...), away...)
		picks := append(ids(watch), ids(away[:20])...)

		kept, removed := entity.KeptFollows(all, picks, 30)

		assert.ElementsMatch(t, picks, ids(kept))
		assert.ElementsMatch(t, ids(away[20:]), ids(removed))
	})

	// @spec components/entity/follow-plan "Fewer picks than the limit"
	t.Run("Fewer picks than the limit", func(t *testing.T) {
		t.Parallel()
		watch := follows("watch", 20, entity.HypeWatch, start)
		home := follows("home", 15, entity.HypeHome, start)
		away := follows("away", 10, entity.HypeAway, start)
		all := append(append(append([]*entity.FollowedArtist{}, watch...), home...), away...)
		picks := append(ids(watch), "not-followed")

		kept, removed := entity.KeptFollows(all, picks, 30)

		require.Len(t, kept, 30)
		assert.ElementsMatch(t, append(ids(watch), ids(away)...), ids(kept))
		assert.ElementsMatch(t, ids(home), ids(removed))
	})

	// @spec components/entity/follow-plan "No picks"
	t.Run("No picks", func(t *testing.T) {
		t.Parallel()
		nearby := follows("nearby", 20, entity.HypeNearby, start)
		away := follows("away", 25, entity.HypeAway, start)
		all := append(append([]*entity.FollowedArtist{}, nearby...), away...)

		kept, removed := entity.KeptFollows(all, nil, 30)

		assert.ElementsMatch(t, append(ids(away), ids(nearby[:5])...), ids(kept))
		assert.ElementsMatch(t, ids(nearby[5:]), ids(removed))
	})

	// @spec components/entity/follow-plan "Within the limit"
	t.Run("Within the limit", func(t *testing.T) {
		t.Parallel()
		all := follows("a", 45, entity.HypeWatch, start)

		kept, removed := entity.KeptFollows(all, nil, 50)

		assert.Len(t, kept, 45)
		assert.Empty(t, removed)
	})

	t.Run("same hype and create time are ordered by artist id", func(t *testing.T) {
		t.Parallel()
		all := []*entity.FollowedArtist{
			{Artist: &entity.Artist{ID: "b"}, Hype: entity.HypeHome, CreateTime: start},
			{Artist: &entity.Artist{ID: "a"}, Hype: entity.HypeHome, CreateTime: start},
		}

		kept, removed := entity.KeptFollows(all, nil, 1)

		assert.Equal(t, []string{"a"}, ids(kept))
		assert.Equal(t, []string{"b"}, ids(removed))
	})
}
