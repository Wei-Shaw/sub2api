//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (s *UserRepoSuite) mustInsertUsageLog(userID int64, createdAt time.Time) {
	s.T().Helper()

	account := mustCreateAccount(s.T(), s.client, &service.Account{Name: "usage-log-account"})
	apiKey := mustCreateApiKey(s.T(), s.client, &service.APIKey{UserID: userID})

	_, err := integrationDB.ExecContext(
		s.ctx,
		`INSERT INTO usage_logs (user_id, api_key_id, account_id, model, input_tokens, output_tokens, total_cost, actual_cost, created_at)
		 VALUES ($1, $2, $3, 'gpt-test', 1, 1, 0.01, 0.01, $4)`,
		userID,
		apiKey.ID,
		account.ID,
		createdAt.UTC(),
	)
	s.Require().NoError(err)
}

func (s *UserRepoSuite) TestListWithFilters_SortByEmailAsc() {
	s.mustCreateUser(&service.User{Email: "z-last@example.com", Username: "z-user"})
	s.mustCreateUser(&service.User{Email: "a-first@example.com", Username: "a-user"})

	users, _, err := s.repo.ListWithFilters(s.ctx, pagination.PaginationParams{
		Page:      1,
		PageSize:  10,
		SortBy:    "email",
		SortOrder: "asc",
	}, service.UserListFilters{})
	s.Require().NoError(err)
	s.Require().Len(users, 2)
	s.Require().Equal("a-first@example.com", users[0].Email)
	s.Require().Equal("z-last@example.com", users[1].Email)
}

func (s *UserRepoSuite) TestList_DefaultSortByNewestFirst() {
	first := s.mustCreateUser(&service.User{Email: "first@example.com"})
	second := s.mustCreateUser(&service.User{Email: "second@example.com"})

	users, _, err := s.repo.List(s.ctx, pagination.PaginationParams{Page: 1, PageSize: 10})
	s.Require().NoError(err)
	s.Require().Len(users, 2)
	s.Require().Equal(second.ID, users[0].ID)
	s.Require().Equal(first.ID, users[1].ID)
}

func (s *UserRepoSuite) TestCreateAndRead_PreservesSignupSourceAndActivityTimestamps() {
	lastLoginAt := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Microsecond)
	lastActiveAt := time.Now().Add(-30 * time.Minute).UTC().Truncate(time.Microsecond)

	created := s.mustCreateUser(&service.User{
		Email:        "identity-meta@example.com",
		SignupSource: "linuxdo",
		LastLoginAt:  &lastLoginAt,
		LastActiveAt: &lastActiveAt,
	})

	got, err := s.repo.GetByID(s.ctx, created.ID)
	s.Require().NoError(err)
	s.Require().Equal("linuxdo", got.SignupSource)
	s.Require().NotNil(got.LastLoginAt)
	s.Require().NotNil(got.LastActiveAt)
	s.Require().True(got.LastLoginAt.Equal(lastLoginAt))
	s.Require().True(got.LastActiveAt.Equal(lastActiveAt))
}

func (s *UserRepoSuite) TestUpdate_PersistsSignupSourceAndActivityTimestamps() {
	created := s.mustCreateUser(&service.User{Email: "identity-update@example.com"})
	lastLoginAt := time.Now().Add(-90 * time.Minute).UTC().Truncate(time.Microsecond)
	lastActiveAt := time.Now().Add(-15 * time.Minute).UTC().Truncate(time.Microsecond)

	created.SignupSource = "oidc"
	created.LastLoginAt = &lastLoginAt
	created.LastActiveAt = &lastActiveAt

	s.Require().NoError(s.repo.Update(s.ctx, created, service.UserUpdateFields{SignupSource: true, LastLoginAt: true, LastActiveAt: true}))

	got, err := s.repo.GetByID(s.ctx, created.ID)
	s.Require().NoError(err)
	s.Require().Equal("oidc", got.SignupSource)
	s.Require().NotNil(got.LastLoginAt)
	s.Require().NotNil(got.LastActiveAt)
	s.Require().True(got.LastLoginAt.Equal(lastLoginAt))
	s.Require().True(got.LastActiveAt.Equal(lastActiveAt))
}

func (s *UserRepoSuite) TestListWithFilters_SortByLastActiveAtAsc() {
	earlier := time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Microsecond)
	later := time.Now().Add(-45 * time.Minute).UTC().Truncate(time.Microsecond)

	s.mustCreateUser(&service.User{Email: "nil-active@example.com"})
	s.mustCreateUser(&service.User{Email: "later-active@example.com", LastActiveAt: &later})
	s.mustCreateUser(&service.User{Email: "earlier-active@example.com", LastActiveAt: &earlier})

	users, _, err := s.repo.ListWithFilters(s.ctx, pagination.PaginationParams{
		Page:      1,
		PageSize:  10,
		SortBy:    "last_active_at",
		SortOrder: "asc",
	}, service.UserListFilters{})
	s.Require().NoError(err)
	s.Require().Len(users, 3)
	s.Require().Equal("earlier-active@example.com", users[0].Email)
	s.Require().Equal("later-active@example.com", users[1].Email)
	s.Require().Equal("nil-active@example.com", users[2].Email)
}

func (s *UserRepoSuite) TestGetLatestUsedAtByUserIDs_UsesUsageLogs() {
	older := time.Now().Add(-4 * time.Hour).UTC().Truncate(time.Second)
	newer := time.Now().Add(-90 * time.Minute).UTC().Truncate(time.Second)

	userWithUsage := s.mustCreateUser(&service.User{Email: "usage-source@example.com"})
	userWithoutUsage := s.mustCreateUser(&service.User{Email: "usage-missing@example.com"})
	s.mustInsertUsageLog(userWithUsage.ID, older)
	s.mustInsertUsageLog(userWithUsage.ID, newer)

	got, err := s.repo.GetLatestUsedAtByUserIDs(s.ctx, []int64{userWithUsage.ID, userWithoutUsage.ID})
	s.Require().NoError(err)
	s.Require().Contains(got, userWithUsage.ID)
	s.Require().NotContains(got, userWithoutUsage.ID)
	s.Require().NotNil(got[userWithUsage.ID])
	s.Require().True(got[userWithUsage.ID].Equal(newer))
}

// The latest usage lookup must return each user's newest row even when older
// rows are inserted after it and must never widen the result set with users
// that have no usage history.
func (s *UserRepoSuite) TestGetLatestUsedAtByUserIDs_PicksLatestPerUserRegardlessOfInsertOrder() {
	oldest := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	middle := time.Now().Add(-24 * time.Hour).UTC().Truncate(time.Second)
	newest := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)

	userA := s.mustCreateUser(&service.User{Email: "latest-a@example.com"})
	userB := s.mustCreateUser(&service.User{Email: "latest-b@example.com"})
	userWithoutUsage := s.mustCreateUser(&service.User{Email: "latest-none@example.com"})

	// Insert A out of chronological order, then B with a single row.
	s.mustInsertUsageLog(userA.ID, middle)
	s.mustInsertUsageLog(userA.ID, newest)
	s.mustInsertUsageLog(userA.ID, oldest)
	s.mustInsertUsageLog(userB.ID, oldest)

	got, err := s.repo.GetLatestUsedAtByUserIDs(s.ctx, []int64{userA.ID, userB.ID, userWithoutUsage.ID})
	s.Require().NoError(err)
	s.Require().Len(got, 2)
	s.Require().Contains(got, userA.ID)
	s.Require().Contains(got, userB.ID)
	s.Require().NotContains(got, userWithoutUsage.ID)
	s.Require().True(got[userA.ID].Equal(newest))
	s.Require().True(got[userB.ID].Equal(oldest))

	single, err := s.repo.GetLatestUsedAtByUserID(s.ctx, userA.ID)
	s.Require().NoError(err)
	s.Require().NotNil(single)
	s.Require().True(single.Equal(newest))
}

func (s *UserRepoSuite) TestGetLatestUsedAtByUserIDs_EmptyInputReturnsEmptyMap() {
	got, err := s.repo.GetLatestUsedAtByUserIDs(s.ctx, nil)
	s.Require().NoError(err)
	s.Require().NotNil(got)
	s.Require().Empty(got)

	got, err = s.repo.GetLatestUsedAtByUserIDs(s.ctx, []int64{})
	s.Require().NoError(err)
	s.Require().NotNil(got)
	s.Require().Empty(got)
}

func (s *UserRepoSuite) TestListWithFilters_SortByLastUsedAtDesc_UsesUsageLogsNotLastActiveAt() {
	lastUsedOlder := time.Now().Add(-6 * time.Hour).UTC().Truncate(time.Second)
	lastUsedNewer := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	lastActiveVeryRecent := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)

	nilUsage := s.mustCreateUser(&service.User{Email: "nil-last-used@example.com"})
	wrongSource := s.mustCreateUser(&service.User{
		Email:        "active-not-usage@example.com",
		LastActiveAt: &lastActiveVeryRecent,
	})
	rightSource := s.mustCreateUser(&service.User{Email: "usage-wins@example.com"})

	s.mustInsertUsageLog(wrongSource.ID, lastUsedOlder)
	s.mustInsertUsageLog(rightSource.ID, lastUsedNewer)

	users, _, err := s.repo.ListWithFilters(s.ctx, pagination.PaginationParams{
		Page:      1,
		PageSize:  10,
		SortBy:    "last_used_at",
		SortOrder: "desc",
	}, service.UserListFilters{})
	s.Require().NoError(err)
	s.Require().Len(users, 3)
	s.Require().Equal(rightSource.ID, users[0].ID)
	s.Require().Equal(wrongSource.ID, users[1].ID)
	s.Require().Equal(nilUsage.ID, users[2].ID)
}

func (s *UserRepoSuite) TestListWithFilters_LastUsedAtAcrossPages() {
	now := time.Now().UTC().Truncate(time.Second)
	tie1 := s.mustCreateUser(&service.User{Email: "sort-tie1@example.com"})
	empty1 := s.mustCreateUser(&service.User{Email: "sort-empty1@example.com"})
	older := s.mustCreateUser(&service.User{Email: "sort-older@example.com"})
	empty2 := s.mustCreateUser(&service.User{Email: "sort-empty2@example.com"})
	tie2 := s.mustCreateUser(&service.User{Email: "sort-tie2@example.com"})
	excluded := s.mustCreateUser(&service.User{Email: "sort-disabled@example.com", Status: service.StatusDisabled})
	s.mustInsertUsageLog(tie1.ID, now)
	s.mustInsertUsageLog(tie1.ID, now.Add(-2*time.Hour))
	s.mustInsertUsageLog(older.ID, now.Add(-time.Hour))
	s.mustInsertUsageLog(tie2.ID, now)
	s.mustInsertUsageLog(excluded.ID, now)

	for _, tc := range []struct {
		order string
		want  []int64
	}{
		{"asc", []int64{empty1.ID, empty2.ID, older.ID, tie1.ID, tie2.ID}},
		{"desc", []int64{tie2.ID, tie1.ID, older.ID, empty2.ID, empty1.ID}},
	} {
		s.Run(tc.order, func() {
			for page := 1; page <= 3; page++ {
				users, result, err := s.repo.ListWithFilters(s.ctx, pagination.PaginationParams{
					Page: page, PageSize: 2, SortBy: "last_used_at", SortOrder: tc.order,
				}, service.UserListFilters{Status: service.StatusActive})
				s.Require().NoError(err)
				s.Require().Equal(int64(len(tc.want)), result.Total)
				var got []int64
				for _, u := range users {
					got = append(got, u.ID)
				}
				s.Require().Equal(tc.want[(page-1)*2:min(page*2, len(tc.want))], got)
			}
		})
	}
}

func TestUserRepoSortSuiteSmoke(_ *testing.T) {}

func (s *UserRepoSuite) TestListWithFilters_UsageSortBeforePagination() {
	now := time.Now()
	low := s.mustCreateUser(&service.User{Email: "usage-sort-low@example.com"})
	high := s.mustCreateUser(&service.User{Email: "usage-sort-high@example.com"})
	tie1 := s.mustCreateUser(&service.User{Email: "usage-sort-tie1@example.com"})
	tie2 := s.mustCreateUser(&service.User{Email: "usage-sort-tie2@example.com"})
	zero := s.mustCreateUser(&service.User{Email: "usage-sort-zero@example.com"})
	excluded := s.mustCreateUser(&service.User{Email: "usage-sort-disabled@example.com", Status: service.StatusDisabled})
	other := s.mustCreateUser(&service.User{Email: "unmatched@example.com"})
	for _, entry := range []struct {
		id   int64
		cost float64
	}{{low.ID, 1}, {high.ID, 9}, {tie1.ID, 4}, {tie2.ID, 4}, {excluded.ID, 100}, {other.ID, 200}} {
		s.mustInsertUsageLog(entry.id, now)
		_, err := integrationDB.ExecContext(s.ctx, "UPDATE usage_logs SET actual_cost = $1 WHERE user_id = $2", entry.cost, entry.id)
		s.Require().NoError(err)
	}
	// Account fallback applies when no group is recorded.
	_, err := integrationDB.ExecContext(s.ctx, "UPDATE accounts SET platform = 'openai' WHERE id IN (SELECT account_id FROM usage_logs)")
	s.Require().NoError(err)
	// A prior-day cost affects only the rolling period, and an expired cost
	// must not affect either ordering. Zero-cost rows remain zero usage.
	s.mustInsertUsageLog(low.ID, now.AddDate(0, 0, -2))
	_, err = integrationDB.ExecContext(s.ctx, "UPDATE usage_logs SET actual_cost = 20 WHERE user_id = $1 AND created_at < $2", low.ID, now.AddDate(0, 0, -1))
	s.Require().NoError(err)
	s.mustInsertUsageLog(zero.ID, now.AddDate(0, 0, -40))
	s.mustInsertUsageLog(zero.ID, now)
	_, err = integrationDB.ExecContext(s.ctx, "UPDATE usage_logs SET actual_cost = CASE WHEN created_at < $1 THEN 1000 ELSE 0 END WHERE user_id = $2", now.AddDate(0, 0, -30), zero.ID)
	s.Require().NoError(err)

	filters := service.UserListFilters{Search: "usage-sort-", Status: service.StatusActive}
	for _, tc := range []struct {
		key, order string
		want       []int64
	}{
		{"usage_today", "desc", []int64{high.ID, tie2.ID, tie1.ID, low.ID, zero.ID}},
		{"usage_today", "asc", []int64{zero.ID, low.ID, tie1.ID, tie2.ID, high.ID}},
		{"usage_total", "desc", []int64{low.ID, high.ID, tie2.ID, tie1.ID, zero.ID}},
		{"usage_total", "asc", []int64{zero.ID, tie1.ID, tie2.ID, high.ID, low.ID}},
		{"usage_openai_today", "desc", []int64{high.ID, tie2.ID, tie1.ID, low.ID, zero.ID}},
		{"usage_anthropic_today", "asc", []int64{low.ID, high.ID, tie1.ID, tie2.ID, zero.ID}},
	} {
		s.Run(tc.key+"_"+tc.order, func() {
			var got []int64
			for page := 1; page <= 3; page++ {
				users, result, err := s.repo.ListWithFilters(s.ctx, pagination.PaginationParams{Page: page, PageSize: 2, SortBy: tc.key, SortOrder: tc.order}, filters)
				s.Require().NoError(err)
				s.Require().Equal(int64(5), result.Total)
				for _, u := range users {
					got = append(got, u.ID)
				}
			}
			s.Require().Equal(tc.want, got)
		})
	}
}
