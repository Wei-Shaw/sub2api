//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	turnRecheckGroupID   = int64(4701)
	turnRecheckAccountID = int64(9971)
	turnRecheckParentID  = int64(9972)
	turnRecheckModel     = "gpt-5.1"
)

type turnRecheckAccountRepo struct {
	AccountRepository
	account   Account
	parent    *Account
	parentErr error
	deadlines []time.Time
}

func (r *turnRecheckAccountRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	deadline, _ := ctx.Deadline()
	r.deadlines = append(r.deadlines, deadline)
	if id == turnRecheckAccountID {
		account := r.account
		return &account, nil
	}
	if r.parentErr != nil {
		return nil, r.parentErr
	}
	return r.parent, nil
}

type turnRecheckGroupRepo struct {
	GroupRepository
	group     *Group
	err       error
	deadlines []time.Time
}

func (r *turnRecheckGroupRepo) GetByIDLite(ctx context.Context, _ int64) (*Group, error) {
	deadline, _ := ctx.Deadline()
	r.deadlines = append(r.deadlines, deadline)
	return r.group, r.err
}

// HTTP selection skips an account whose parent or group cannot be read. An open
// WebSocket leaves it only for a state that was read.
func TestOpenAIAccountRecheck_SeparatesFailedReadsFromIneligibleAccounts(t *testing.T) {
	readFailed := errors.New("connection reset by peer")
	future := time.Now().Add(time.Hour)
	cases := []struct {
		name       string
		change     func(*turnRecheckAccountRepo, *turnRecheckGroupRepo)
		httpUsable bool
		wsReason   string
		wsErr      error
	}{
		{"all readable", func(*turnRecheckAccountRepo, *turnRecheckGroupRepo) {}, true, "", nil},
		{"parent unreadable", func(a *turnRecheckAccountRepo, _ *turnRecheckGroupRepo) {
			a.parentErr = readFailed
		}, false, "", readFailed},
		{"parent read timed out", func(a *turnRecheckAccountRepo, _ *turnRecheckGroupRepo) {
			a.parentErr = context.DeadlineExceeded
		}, false, "", context.DeadlineExceeded},
		{"parent deleted", func(a *turnRecheckAccountRepo, _ *turnRecheckGroupRepo) {
			a.parentErr = ErrAccountNotFound
		}, false, "parent_unhealthy", nil},
		{"parent cooling down", func(a *turnRecheckAccountRepo, _ *turnRecheckGroupRepo) {
			a.parent.TempUnschedulableUntil = &future
		}, false, "parent_unhealthy", nil},
		{"group unreadable", func(_ *turnRecheckAccountRepo, g *turnRecheckGroupRepo) {
			g.err = readFailed
		}, false, "", readFailed},
		{"group unreadable, privacy set", func(a *turnRecheckAccountRepo, g *turnRecheckGroupRepo) {
			a.account.Extra = map[string]any{"privacy_mode": PrivacyModeTrainingOff}
			g.err = readFailed
		}, true, "", nil},
		{"group deleted", func(_ *turnRecheckAccountRepo, g *turnRecheckGroupRepo) {
			g.err = ErrGroupNotFound
		}, false, "privacy_not_set", nil},
		{"group requires privacy", func(_ *turnRecheckAccountRepo, g *turnRecheckGroupRepo) {
			g.group.RequirePrivacySet = true
		}, false, "privacy_not_set", nil},
		{"parent unreadable, removed from group", func(a *turnRecheckAccountRepo, _ *turnRecheckGroupRepo) {
			a.parentErr = readFailed
			a.account.GroupIDs = []int64{30}
		}, false, "group_mismatch", nil},
		{"group unreadable, parent cooling down", func(a *turnRecheckAccountRepo, g *turnRecheckGroupRepo) {
			g.err = readFailed
			a.parent.TempUnschedulableUntil = &future
		}, false, "parent_unhealthy", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parentID, groupID := turnRecheckParentID, turnRecheckGroupID
			accounts := &turnRecheckAccountRepo{
				account: Account{
					ID: turnRecheckAccountID, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
					Status: StatusActive, Schedulable: true, Concurrency: 1,
					GroupIDs: []int64{groupID}, ParentAccountID: &parentID,
				},
				parent: &Account{ID: parentID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive},
			}
			groups := &turnRecheckGroupRepo{group: &Group{ID: groupID, Platform: PlatformOpenAI}}
			tc.change(accounts, groups)
			svc := &OpenAIGatewayService{
				accountRepo:       accounts,
				schedulerSnapshot: &SchedulerSnapshotService{accountRepo: accounts, groupRepo: groups},
			}

			selected := accounts.account
			usable := svc.recheckSelectedOpenAIAccountFromDB(context.Background(), &selected, &groupID, PlatformOpenAI, turnRecheckModel, false, "")
			require.Equal(t, tc.httpUsable, usable != nil)

			accounts.deadlines, groups.deadlines = nil, nil
			_, reason, err := svc.readOpenAIWSTurnAccount(context.Background(), turnRecheckAccountID, &groupID, PlatformOpenAI, turnRecheckModel, "")
			require.Equal(t, tc.wsReason, reason)
			require.ErrorIs(t, err, tc.wsErr)
			closeErr := svc.RecheckOpenAIWSTurnAccount(context.Background(), &selected, &groupID, "", PlatformOpenAI, turnRecheckModel, "")
			require.Equal(t, tc.wsReason != "", closeErr != nil)
			require.True(t, closeErr == nil || errors.Is(closeErr, ErrOpenAIWSTurnAccountChanged))

			for _, deadline := range append(accounts.deadlines, groups.deadlines...) {
				require.False(t, deadline.IsZero(), "every read of the recheck is bounded")
			}
		})
	}
}
