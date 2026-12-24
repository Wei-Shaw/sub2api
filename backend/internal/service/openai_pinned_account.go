package service

import (
	"context"
	"errors"
	"fmt"
)

// PinnedAccountHeader lets API keys in the configured probe group pin a single
// account for the current request without mutating any group memberships.
const PinnedAccountHeader = "X-Sub2api-Account-Id"

type pinnedAccountIDCtxKey struct{}

// WithPinnedAccountID attaches a validated pinned account ID to ctx.
// Only authentication middleware may call this after verifying that the API key
// belongs to config.Gateway.ProbeGroupID.
func WithPinnedAccountID(ctx context.Context, accountID int64) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if accountID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, pinnedAccountIDCtxKey{}, accountID)
}

// PinnedAccountIDFromContext returns the pinned account ID if the request has
// been authorized to target a single account.
func PinnedAccountIDFromContext(ctx context.Context) (int64, bool) {
	if ctx == nil {
		return 0, false
	}
	id, ok := ctx.Value(pinnedAccountIDCtxKey{}).(int64)
	if !ok || id <= 0 {
		return 0, false
	}
	return id, true
}

func (s *OpenAIGatewayService) listPinnedOpenAIAccount(ctx context.Context, platform string) ([]Account, error) {
	pinnedID, ok := PinnedAccountIDFromContext(ctx)
	if !ok {
		return nil, nil
	}
	if s == nil || (s.schedulerSnapshot == nil && s.accountRepo == nil) {
		return nil, nil
	}
	account, err := s.getSchedulableAccount(ctx, pinnedID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("query pinned account failed: %w", err)
	}
	if account == nil || !openAISchedulingPlatformMatchesAccount(ctx, account, platform) {
		return nil, nil
	}
	return []Account{*account}, nil
}

func (s *OpenAIGatewayService) openAIAccountMatchesSchedulingGroupForContext(ctx context.Context, account *Account, groupID *int64) bool {
	if pinnedID, ok := PinnedAccountIDFromContext(ctx); ok {
		return account != nil && account.ID == pinnedID
	}
	return s.openAIAccountMatchesSchedulingGroup(account, groupID)
}

func (s *OpenAIGatewayService) getOpenAIWSStateStoreForContext(ctx context.Context) OpenAIWSStateStore {
	if _, pinned := PinnedAccountIDFromContext(ctx); pinned {
		return nil
	}
	return s.getOpenAIWSStateStore()
}
