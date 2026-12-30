//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
)

func TestAccountOpenAIIgnoreDefaultServiceTierDowngrade(t *testing.T) {
	tests := []struct {
		name        string
		account     *Account
		wantFlag    bool
		wantIgnores bool
	}{
		{
			name:        "nil account",
			account:     nil,
			wantFlag:    false,
			wantIgnores: false,
		},
		{
			name:        "openai oauth ignores default without extra flag",
			account:     &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth},
			wantFlag:    false,
			wantIgnores: true,
		},
		{
			name:        "openai setup token ignores default without extra flag",
			account:     &Account{Platform: PlatformOpenAI, Type: AccountTypeSetupToken},
			wantFlag:    false,
			wantIgnores: true,
		},
		{
			name: "openai oauth ignores explicit false flag",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeOAuth,
				Extra:    map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: false},
			},
			wantFlag:    false,
			wantIgnores: true,
		},
		{
			name:        "openai apikey defaults to disabled",
			account:     &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
			wantFlag:    false,
			wantIgnores: false,
		},
		{
			name: "openai apikey explicit true enables opt-in",
			account: &Account{
				Credentials: map[string]any{"base_url": "https://relay.example/v1"},
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Extra:       map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
			},
			wantFlag:    true,
			wantIgnores: true,
		},
		{
			name: "openai apikey explicit false stays disabled",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeAPIKey,
				Extra:    map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: false},
			},
			wantFlag:    false,
			wantIgnores: false,
		},
		{
			name: "openai apikey malformed value stays disabled",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeAPIKey,
				Extra:    map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: "true"},
			},
			wantFlag:    false,
			wantIgnores: false,
		},
		{
			name: "non-openai apikey stays disabled even when extra flag is true",
			account: &Account{
				Platform: PlatformGrok,
				Type:     AccountTypeAPIKey,
				Extra:    map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
			},
			wantFlag:    false,
			wantIgnores: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.wantFlag, tt.account.IsOpenAIIgnoreDefaultServiceTierDowngradeEnabled())
			require.Equal(t, tt.wantIgnores, tt.account.IgnoresOpenAIDefaultServiceTierDowngrade())
		})
	}
}

func TestNormalizeOpenAIIgnoreDefaultServiceTierDowngradeExtra(t *testing.T) {
	t.Run("openai apikey preserves explicit true", func(t *testing.T) {
		extra, err := normalizeOpenAIIgnoreDefaultServiceTierDowngradeExtra(
			PlatformOpenAI,
			AccountTypeAPIKey,
			map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
		)
		require.NoError(t, err)
		require.Equal(t, true, extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])
	})

	t.Run("openai apikey omits explicit false", func(t *testing.T) {
		extra, err := normalizeOpenAIIgnoreDefaultServiceTierDowngradeExtra(
			PlatformOpenAI,
			AccountTypeAPIKey,
			map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: false},
		)
		require.NoError(t, err)
		_, exists := extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey]
		require.False(t, exists)
	})

	t.Run("openai oauth strips flag", func(t *testing.T) {
		extra, err := normalizeOpenAIIgnoreDefaultServiceTierDowngradeExtra(
			PlatformOpenAI,
			AccountTypeOAuth,
			map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
		)
		require.NoError(t, err)
		_, exists := extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey]
		require.False(t, exists)
	})

	t.Run("openai malformed value is rejected", func(t *testing.T) {
		for _, bad := range []any{"true", 1, nil} {
			_, err := normalizeOpenAIIgnoreDefaultServiceTierDowngradeExtra(
				PlatformOpenAI,
				AccountTypeAPIKey,
				map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: bad},
			)
			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
			var appErr *infraerrors.ApplicationError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, "OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_INVALID", appErr.Reason)
		}
	})

	t.Run("non-openai extra is untouched", func(t *testing.T) {
		input := map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: "custom"}
		extra, err := normalizeOpenAIIgnoreDefaultServiceTierDowngradeExtra(PlatformAnthropic, AccountTypeAPIKey, input)
		require.NoError(t, err)
		require.Equal(t, input, extra)
	})
}

type serviceTierExtraRepoStub struct {
	accountRepoStub
	account          *Account
	accounts         []*Account
	createdAccount   *Account
	lastUpdateExtra  map[string]any
	updateExtraCalls int
	lastBulkUpdate   AccountBulkUpdate
	bulkUpdateCalls  int
	duplicateCreated *Account
}

func (r *serviceTierExtraRepoStub) Create(_ context.Context, account *Account) error {
	account.ID = 1
	r.account = account
	r.createdAccount = account
	return nil
}

func (r *serviceTierExtraRepoStub) GetByID(_ context.Context, _ int64) (*Account, error) {
	return r.account, nil
}

func (r *serviceTierExtraRepoStub) GetByIDs(_ context.Context, _ []int64) ([]*Account, error) {
	if r.accounts != nil {
		return r.accounts, nil
	}
	if r.account == nil {
		return nil, nil
	}
	return []*Account{r.account}, nil
}

func (r *serviceTierExtraRepoStub) Update(_ context.Context, account *Account) error {
	r.account = account
	return nil
}

func (r *serviceTierExtraRepoStub) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	r.updateExtraCalls++
	r.lastUpdateExtra = updates
	return nil
}

func (r *serviceTierExtraRepoStub) BulkUpdate(_ context.Context, _ []int64, updates AccountBulkUpdate) (int64, error) {
	r.bulkUpdateCalls++
	r.lastBulkUpdate = updates
	return int64(len(r.accounts)), nil
}

func (r *serviceTierExtraRepoStub) ListShadowsByParent(_ context.Context, _ int64) ([]*Account, error) {
	return nil, nil
}

func (r *serviceTierExtraRepoStub) ListWithFilters(_ context.Context, _ pagination.PaginationParams, _, _, _, _ string, _ int64, _ string) ([]Account, *pagination.PaginationResult, error) {
	items := make([]Account, 0, len(r.accounts))
	for _, acc := range r.accounts {
		if acc != nil {
			items = append(items, *acc)
		}
	}
	return items, &pagination.PaginationResult{Total: int64(len(items))}, nil
}

func (r *serviceTierExtraRepoStub) CreateWithAccountGroups(_ context.Context, account *Account, _ []AccountGroup) error {
	account.ID = 2
	r.duplicateCreated = account
	return nil
}

func TestAdminServiceCreateAccount_OpenAIIgnoreDefaultServiceTierDowngrade(t *testing.T) {
	t.Run("persists true on openai apikey", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{}
		svc := &adminServiceImpl{accountRepo: repo}

		account, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
			Name:                 "codex-relay",
			Platform:             PlatformOpenAI,
			Type:                 AccountTypeAPIKey,
			Credentials:          map[string]any{"api_key": "sk-test", "base_url": "http://127.0.0.1:8080"},
			Extra:                map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
			SkipDefaultGroupBind: true,
		})

		require.NoError(t, err)
		require.Equal(t, true, account.Extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])
	})

	t.Run("omits false default on openai apikey", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{}
		svc := &adminServiceImpl{accountRepo: repo}

		account, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
			Name:                 "official-openai",
			Platform:             PlatformOpenAI,
			Type:                 AccountTypeAPIKey,
			Credentials:          map[string]any{"api_key": "sk-test"},
			Extra:                map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: false},
			SkipDefaultGroupBind: true,
		})

		require.NoError(t, err)
		_, exists := account.Extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey]
		require.False(t, exists)
	})

	t.Run("rejects malformed value on openai", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{}
		svc := &adminServiceImpl{accountRepo: repo}

		account, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
			Name:                 "bad",
			Platform:             PlatformOpenAI,
			Type:                 AccountTypeAPIKey,
			Credentials:          map[string]any{"api_key": "sk-test"},
			Extra:                map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: "true"},
			SkipDefaultGroupBind: true,
		})

		require.Nil(t, account)
		require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
		require.Nil(t, repo.createdAccount)
	})
}

func TestAdminServiceUpdateAccount_OpenAIIgnoreDefaultServiceTierDowngrade(t *testing.T) {
	t.Run("enables and clears flag on openai apikey", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{account: &Account{
			Credentials: map[string]any{"base_url": "https://relay.example"},
			ID:          1,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Extra:       map[string]any{},
		}}
		svc := &adminServiceImpl{accountRepo: repo}

		updated, err := svc.UpdateAccount(context.Background(), 1, &UpdateAccountInput{
			Extra: map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
		})
		require.NoError(t, err)
		require.Equal(t, true, updated.Extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])

		cleared, err := svc.UpdateAccount(context.Background(), 1, &UpdateAccountInput{
			Extra: map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: false},
		})
		require.NoError(t, err)
		_, exists := cleared.Extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey]
		require.False(t, exists)
	})

	t.Run("preserves flag when updating non-extra fields on openai apikey", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{account: &Account{
			Credentials: map[string]any{"base_url": "https://relay.example"},
			ID:          1,
			Name:        "old-name",
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Extra:       map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
		}}
		svc := &adminServiceImpl{accountRepo: repo}

		updated, err := svc.UpdateAccount(context.Background(), 1, &UpdateAccountInput{
			Name: "new-name",
		})
		require.NoError(t, err)
		require.Equal(t, "new-name", updated.Name)
		require.Equal(t, true, updated.Extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])
	})

	t.Run("strips flag when account type changes away from apikey without extra payload", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{account: &Account{
			ID:       1,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Extra:    map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
		}}
		svc := &adminServiceImpl{accountRepo: repo}

		updated, err := svc.UpdateAccount(context.Background(), 1, &UpdateAccountInput{
			Type: AccountTypeOAuth,
		})
		require.NoError(t, err)
		_, exists := updated.Extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey]
		require.False(t, exists)
	})

	t.Run("rejects malformed value on update", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{account: &Account{
			ID:       1,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
		}}
		svc := &adminServiceImpl{accountRepo: repo}

		updated, err := svc.UpdateAccount(context.Background(), 1, &UpdateAccountInput{
			Extra: map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: 1},
		})
		require.Nil(t, updated)
		require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
	})
}

func TestAdminServiceDuplicateAccount_PreservesOpenAIIgnoreDefaultServiceTierDowngrade(t *testing.T) {
	repo := &serviceTierExtraRepoStub{account: &Account{
		ID:          1,
		Name:        "relay-source",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "http://127.0.0.1:8080"},
		Extra:       map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
	}}
	svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo}

	dup, err := svc.DuplicateAccount(context.Background(), 1, "", "")
	require.NoError(t, err)
	require.NotNil(t, dup)
	require.Equal(t, true, dup.Extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])
}

func TestAdminServiceUpdateAccountExtra_OpenAIIgnoreDefaultServiceTierDowngrade(t *testing.T) {
	t.Run("allows true and false for openai apikey JSONB merge", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{account: &Account{
			Credentials: map[string]any{"base_url": "https://relay.example"},
			ID:          1,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
		}}
		svc := &adminServiceImpl{accountRepo: repo}

		require.NoError(t, svc.UpdateAccountExtra(context.Background(), 1, map[string]any{
			OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true,
		}))
		require.Equal(t, true, repo.lastUpdateExtra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])

		require.NoError(t, svc.UpdateAccountExtra(context.Background(), 1, map[string]any{
			OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: false,
		}))
		require.Equal(t, false, repo.lastUpdateExtra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])
	})

	t.Run("rejects malformed value", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{account: &Account{
			ID:       1,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
		}}
		svc := &adminServiceImpl{accountRepo: repo}

		err := svc.UpdateAccountExtra(context.Background(), 1, map[string]any{
			OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: "true",
		})
		require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
		require.Zero(t, repo.updateExtraCalls)
	})

	t.Run("rejects non-apikey openai account", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{account: &Account{
			ID:       1,
			Platform: PlatformOpenAI,
			Type:     AccountTypeOAuth,
		}}
		svc := &adminServiceImpl{accountRepo: repo}

		err := svc.UpdateAccountExtra(context.Background(), 1, map[string]any{
			OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true,
		})
		require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
		var appErr *infraerrors.ApplicationError
		require.ErrorAs(t, err, &appErr)
		require.Equal(t, "OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_ACCOUNT_INVALID", appErr.Reason)
		require.Zero(t, repo.updateExtraCalls)
	})
}

func TestServiceTierBillingAddressChange(t *testing.T) {
	const key = OpenAIIgnoreDefaultServiceTierDowngradeExtraKey
	repo := &serviceTierExtraRepoStub{account: &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://relay.example/v1"}, Extra: map[string]any{key: true}}}
	svc := &adminServiceImpl{accountRepo: repo}
	ctx := context.Background()
	updated, err := svc.UpdateAccount(ctx, 1, &UpdateAccountInput{Credentials: map[string]any{"base_url": "https://api.openai.com"}})
	require.NoError(t, err)
	require.NotContains(t, updated.Extra, key)
	require.Error(t, svc.UpdateAccountExtra(ctx, 1, map[string]any{key: true}))
	require.Zero(t, repo.updateExtraCalls)
	updated, err = svc.UpdateAccount(ctx, 1, &UpdateAccountInput{Credentials: map[string]any{"base_url": "https://relay.example/v1"}})
	require.NoError(t, err)
	require.NotContains(t, updated.Extra, key)
	require.Equal(t, "default", ResolveOpenAIServiceTierBilling(updated, "priority", "default").Billing)
}

func TestServiceTierBillingBulkEffectiveAddress(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		credentials map[string]any
		enabled     bool
		reject      bool
	}{
		{name: "mixed", enabled: true, reject: true},
		{name: "disable mixed"},
		{name: "move to official", credentials: map[string]any{"base_url": "https://API.OPENAI.COM.:443/v1"}, enabled: true, reject: true},
		{name: "move to relay", credentials: map[string]any{"base_url": "https://relay.example/v1"}, enabled: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			repo := &serviceTierExtraRepoStub{accounts: []*Account{
				{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://relay.example"}},
				{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
			}}
			svc := &adminServiceImpl{accountRepo: repo}
			_, err := svc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{
				AccountIDs: []int64{1, 2}, Credentials: testCase.credentials,
				Extra: map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: testCase.enabled},
			})
			if testCase.reject {
				require.Zero(t, repo.bulkUpdateCalls)
				require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
				return
			}
			require.NoError(t, err)
			require.Equal(t, 1, repo.bulkUpdateCalls)
		})
	}
}

func TestAdminServiceBulkUpdateAccounts_OpenAIIgnoreDefaultServiceTierDowngrade(t *testing.T) {
	t.Run("allows enabling and disabling on openai apikey targets", func(t *testing.T) {
		for _, value := range []bool{true, false} {
			repo := &serviceTierExtraRepoStub{accounts: []*Account{
				{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://one.example"}},
				{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://two.example"}},
			}}
			svc := &adminServiceImpl{accountRepo: repo}

			res, err := svc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{
				AccountIDs: []int64{1, 2},
				Extra:      map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: value},
			})

			require.NoError(t, err)
			require.NotNil(t, res)
			require.Equal(t, 1, repo.bulkUpdateCalls)
			require.Equal(t, value, repo.lastBulkUpdate.Extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])
		}
	})

	t.Run("rejects malformed value", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{accounts: []*Account{
			{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		}}
		svc := &adminServiceImpl{accountRepo: repo}

		res, err := svc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{
			AccountIDs: []int64{1},
			Extra:      map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: "yes"},
		})

		require.Nil(t, res)
		require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
		require.Zero(t, repo.bulkUpdateCalls)
	})

	t.Run("rejects oauth setup-token or non-openai targets", func(t *testing.T) {
		badTargets := []*Account{
			{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
			{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeSetupToken},
			{ID: 3, Platform: PlatformAnthropic, Type: AccountTypeAPIKey},
		}
		for _, target := range badTargets {
			repo := &serviceTierExtraRepoStub{accounts: []*Account{target}}
			svc := &adminServiceImpl{accountRepo: repo}

			res, err := svc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{
				AccountIDs: []int64{target.ID},
				Extra:      map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
			})

			require.Nil(t, res)
			var appErr *infraerrors.ApplicationError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, "OPENAI_BULK_TARGET_INVALID", appErr.Reason)
			require.Zero(t, repo.bulkUpdateCalls)
		}
	})

	t.Run("resolves filtered targets and enforces openai apikey eligibility", func(t *testing.T) {
		repo := &serviceTierExtraRepoStub{accounts: []*Account{
			{ID: 10, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://one.example"}},
			{ID: 11, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://two.example"}},
		}}
		svc := &adminServiceImpl{accountRepo: repo}

		res, err := svc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{
			Filters: &BulkUpdateAccountFilters{Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
			Extra:   map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
		})
		require.NoError(t, err)
		require.Equal(t, 2, res.Success)
		require.Equal(t, 1, repo.bulkUpdateCalls)
		require.Equal(t, true, repo.lastBulkUpdate.Extra[OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])

		mixedRepo := &serviceTierExtraRepoStub{accounts: []*Account{
			{ID: 10, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
			{ID: 12, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
		}}
		mixedSvc := &adminServiceImpl{accountRepo: mixedRepo}

		res, err = mixedSvc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{
			Filters: &BulkUpdateAccountFilters{Platform: PlatformOpenAI},
			Extra:   map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
		})
		require.Nil(t, res)
		var appErr *infraerrors.ApplicationError
		require.ErrorAs(t, err, &appErr)
		require.Equal(t, "OPENAI_BULK_TARGET_INVALID", appErr.Reason)
		require.Zero(t, mixedRepo.bulkUpdateCalls)
	})
}
