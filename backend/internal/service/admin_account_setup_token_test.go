//go:build unit

package service

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/oauth"
	"github.com/stretchr/testify/require"
)

type setupTokenAccountRepoStub struct {
	mockAccountRepoForGemini
	created *Account
	account *Account
}

func (r *setupTokenAccountRepoStub) Create(ctx context.Context, account *Account) error {
	account.ID = 1001
	r.created = account
	r.account = account
	return nil
}

func (r *setupTokenAccountRepoStub) GetByID(ctx context.Context, id int64) (*Account, error) {
	return r.account, nil
}

func (r *setupTokenAccountRepoStub) Update(ctx context.Context, account *Account) error {
	r.account = account
	return nil
}

func TestCreateAccount_AnthropicDirectSetupTokenNormalization(t *testing.T) {
	t.Run("normalizes defaults and trims access_token when refresh_token omitted", func(t *testing.T) {
		repo := &setupTokenAccountRepoStub{}
		svc := &adminServiceImpl{accountRepo: repo}

		before := time.Now().Unix()
		created, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
			Name:                 "CLI Setup Token",
			Platform:             PlatformAnthropic,
			Type:                 AccountTypeSetupToken,
			SkipDefaultGroupBind: true,
			Credentials: map[string]any{
				"access_token":              "  sk-ant-oat01-example-token  ",
				"refresh_token":             "   ",
				"intercept_warmup_requests": true,
			},
		})
		after := time.Now().Unix()

		require.NoError(t, err)
		require.NotNil(t, created)
		require.Equal(t, "sk-ant-oat01-example-token", created.Credentials["access_token"])
		_, hasRefreshToken := created.Credentials["refresh_token"]
		require.False(t, hasRefreshToken)
		require.Equal(t, "Bearer", created.Credentials["token_type"])
		require.Equal(t, oauth.ScopeInference, created.Credentials["scope"])
		require.Equal(t, strconv.FormatInt(anthropicSetupTokenDefaultExpiresIn, 10), created.Credentials["expires_in"])
		require.Equal(t, true, created.Credentials["intercept_warmup_requests"])

		expiresAt := created.GetCredentialAsTime("expires_at")
		require.NotNil(t, expiresAt)
		require.GreaterOrEqual(t, expiresAt.Unix(), before+anthropicSetupTokenDefaultExpiresIn)
		require.LessOrEqual(t, expiresAt.Unix(), after+anthropicSetupTokenDefaultExpiresIn)
	})

	t.Run("preserves explicitly provided values and supports dummy test tokens", func(t *testing.T) {
		repo := &setupTokenAccountRepoStub{}
		svc := &adminServiceImpl{accountRepo: repo}

		created, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
			Name:                 "Explicit Setup Token",
			Platform:             PlatformAnthropic,
			Type:                 AccountTypeSetupToken,
			SkipDefaultGroupBind: true,
			Credentials: map[string]any{
				"access_token": "dummy-token",
				"token_type":   "CustomBearer",
				"scope":        "user:inference user:profile",
				"expires_in":   int64(7200),
				"expires_at":   int64(1900000000),
			},
		})

		require.NoError(t, err)
		require.Equal(t, "dummy-token", created.Credentials["access_token"])
		require.Equal(t, "CustomBearer", created.Credentials["token_type"])
		require.Equal(t, "user:inference user:profile", created.Credentials["scope"])
		require.Equal(t, int64(7200), created.Credentials["expires_in"])
		require.Equal(t, int64(1900000000), created.Credentials["expires_at"])
	})

	t.Run("does not normalize setup-token with non-empty refresh_token or oauth accounts", func(t *testing.T) {
		repo := &setupTokenAccountRepoStub{}
		svc := &adminServiceImpl{accountRepo: repo}

		createdWithRT, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
			Name:                 "OAuth Setup Token",
			Platform:             PlatformAnthropic,
			Type:                 AccountTypeSetupToken,
			SkipDefaultGroupBind: true,
			Credentials: map[string]any{
				"access_token":  "sk-ant-oat01-with-rt",
				"refresh_token": "sk-ant-ort01-refresh",
			},
		})
		require.NoError(t, err)
		require.Equal(t, "sk-ant-ort01-refresh", createdWithRT.Credentials["refresh_token"])
		_, hasExpiresIn := createdWithRT.Credentials["expires_in"]
		require.False(t, hasExpiresIn)

		createdOAuth, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
			Name:                 "Regular OAuth",
			Platform:             PlatformAnthropic,
			Type:                 AccountTypeOAuth,
			SkipDefaultGroupBind: true,
			Credentials: map[string]any{
				"access_token": "sk-ant-oat01-oauth",
			},
		})
		require.NoError(t, err)
		_, hasScope := createdOAuth.Credentials["scope"]
		require.False(t, hasScope)
	})
}

func TestUpdateAccount_AnthropicDirectSetupTokenNormalization(t *testing.T) {
	t.Run("normalizes direct setup-token and clears empty refresh_token on re-auth update", func(t *testing.T) {
		repo := &setupTokenAccountRepoStub{
			account: &Account{
				ID:       42,
				Platform: PlatformAnthropic,
				Type:     AccountTypeOAuth,
				Status:   StatusActive,
				Credentials: map[string]any{
					"access_token":  "old-access",
					"refresh_token": "old-refresh",
					"expires_in":    "28800",
					"expires_at":    "1000",
				},
			},
		}
		svc := &adminServiceImpl{accountRepo: repo}

		before := time.Now().Unix()
		updated, err := svc.UpdateAccount(context.Background(), 42, &UpdateAccountInput{
			Type: AccountTypeSetupToken,
			Credentials: map[string]any{
				"access_token":  "  sk-ant-oat01-reauth-token  ",
				"refresh_token": "",
			},
		})
		after := time.Now().Unix()

		require.NoError(t, err)
		require.Equal(t, AccountTypeSetupToken, updated.Type)
		require.Equal(t, "sk-ant-oat01-reauth-token", updated.Credentials["access_token"])
		_, hasRefreshToken := updated.Credentials["refresh_token"]
		require.False(t, hasRefreshToken)
		require.Equal(t, "Bearer", updated.Credentials["token_type"])
		require.Equal(t, oauth.ScopeInference, updated.Credentials["scope"])
		require.Equal(t, strconv.FormatInt(anthropicSetupTokenDefaultExpiresIn, 10), updated.Credentials["expires_in"])
		expiresAt := updated.GetCredentialAsTime("expires_at")
		require.NotNil(t, expiresAt)
		require.GreaterOrEqual(t, expiresAt.Unix(), before+anthropicSetupTokenDefaultExpiresIn)
		require.LessOrEqual(t, expiresAt.Unix(), after+anthropicSetupTokenDefaultExpiresIn)
	})
}
