package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveBillingServiceTier(t *testing.T) {
	tests := []struct {
		name       string
		requested  string
		observed   string
		billing    string
		downgraded bool
	}{
		{name: "openai priority served as default", requested: "priority", observed: "default", billing: "default", downgraded: true},
		{name: "anthropic fast served as standard", requested: "fast", observed: "standard", billing: "standard", downgraded: true},
		{name: "ultrafast served as priority", requested: "ultrafast", observed: "priority", billing: "priority", downgraded: true},
		{name: "ultrafast served as default", requested: "ultrafast", observed: "default", billing: "default", downgraded: true},
		{name: "ultrafast honoured", requested: "ultrafast", observed: "ultrafast", billing: "ultrafast"},
		{name: "ultrafast missing declaration", requested: "ultrafast", billing: "ultrafast"},
		{name: "response cannot upgrade to ultrafast", requested: "priority", observed: "ultrafast", billing: "priority"},
		{name: "priority honoured", requested: "priority", observed: "priority", billing: "priority"},
		{name: "no declaration keeps request", requested: "priority", observed: "", billing: "priority"},
		{name: "no request no declaration", requested: "", observed: "", billing: ""},
		{name: "response never raises the tier", requested: "", observed: "priority", billing: ""},
		{name: "flex never raised to default", requested: "flex", observed: "default", billing: "flex"},
		{name: "default echoed for untiered request", requested: "", observed: "default", billing: ""},
		{name: "unknown response tier ignored", requested: "priority", observed: "turbo", billing: "priority"},
		{name: "case and whitespace normalised", requested: " Priority ", observed: "DEFAULT", billing: "default", downgraded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ResolveBillingServiceTier(tt.requested, tt.observed)
			require.Equal(t, tt.billing, got.Billing)
			require.Equal(t, tt.downgraded, got.Downgraded)
		})
	}
}

func TestApplyServiceTierBillingResolutionOnlyRewritesDowngrades(t *testing.T) {
	t.Run("codex exception only covers OpenAI default", func(t *testing.T) {
		require.True(t, codexOAuthResponseTierIsNonAuthoritative("default"))
		require.False(t, codexOAuthResponseTierIsNonAuthoritative("standard"))
		require.False(t, codexOAuthResponseTierIsNonAuthoritative("flex"))
	})

	t.Run("openai downgrade rewrites tier", func(t *testing.T) {
		requested := "priority"
		result := &OpenAIForwardResult{ServiceTier: &requested, UpstreamResponseServiceTier: "default"}
		resolution := ApplyOpenAIServiceTierBillingResolution(&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, result)
		require.True(t, resolution.Downgraded)
		require.NotNil(t, result.ServiceTier)
		require.Equal(t, "default", *result.ServiceTier)
	})

	t.Run("openai honoured tier keeps pointer", func(t *testing.T) {
		requested := "priority"
		result := &OpenAIForwardResult{ServiceTier: &requested, UpstreamResponseServiceTier: "priority"}
		require.False(t, ApplyOpenAIServiceTierBillingResolution(&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, result).Downgraded)
		require.Same(t, &requested, result.ServiceTier)
	})

	t.Run("openai untiered request stays nil", func(t *testing.T) {
		result := &OpenAIForwardResult{UpstreamResponseServiceTier: "priority"}
		require.False(t, ApplyOpenAIServiceTierBillingResolution(&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, result).Downgraded)
		require.Nil(t, result.ServiceTier)
	})

	for _, accountType := range []string{AccountTypeOAuth, AccountTypeSetupToken} {
		t.Run("codex "+accountType+" keeps outbound priority despite default echo", func(t *testing.T) {
			requested := "priority"
			result := &OpenAIForwardResult{ServiceTier: &requested, UpstreamResponseServiceTier: "default"}
			resolution := ApplyOpenAIServiceTierBillingResolution(
				&Account{Platform: PlatformOpenAI, Type: accountType},
				result,
			)
			require.False(t, resolution.Downgraded)
			require.Equal(t, "priority", resolution.Requested)
			require.Equal(t, "default", resolution.Observed)
			require.Equal(t, "priority", resolution.Billing)
			require.Same(t, &requested, result.ServiceTier)
		})

		t.Run("codex "+accountType+" still accepts an explicit flex downgrade", func(t *testing.T) {
			requested := "priority"
			result := &OpenAIForwardResult{ServiceTier: &requested, UpstreamResponseServiceTier: "flex"}
			resolution := ApplyOpenAIServiceTierBillingResolution(
				&Account{Platform: PlatformOpenAI, Type: accountType},
				result,
			)
			require.True(t, resolution.Downgraded)
			require.Equal(t, "flex", resolution.Billing)
			require.Equal(t, "flex", *result.ServiceTier)
		})

		t.Run("codex "+accountType+" response never promotes an untiered request", func(t *testing.T) {
			result := &OpenAIForwardResult{UpstreamResponseServiceTier: "priority"}
			resolution := ApplyOpenAIServiceTierBillingResolution(
				&Account{Platform: PlatformOpenAI, Type: accountType},
				result,
			)
			require.False(t, resolution.Downgraded)
			require.Empty(t, resolution.Billing)
			require.Nil(t, result.ServiceTier)
		})
	}

	t.Run("non-openai oauth still uses the generic response contract", func(t *testing.T) {
		requested := "priority"
		result := &OpenAIForwardResult{ServiceTier: &requested, UpstreamResponseServiceTier: "default"}
		resolution := ApplyOpenAIServiceTierBillingResolution(
			&Account{Platform: PlatformGrok, Type: AccountTypeOAuth},
			result,
		)
		require.True(t, resolution.Downgraded)
		require.Equal(t, "default", resolution.Billing)
		require.Equal(t, "default", *result.ServiceTier)
	})

	t.Run("relay switched to official endpoint honors default", func(t *testing.T) {
		account := &Account{
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"base_url": "https://relay.example/v1"},
			Extra:       map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
		}
		require.Equal(t, "priority", ResolveOpenAIServiceTierBilling(account, "priority", "default").Billing)
		for _, baseURL := range []string{"", "https://api.openai.com", "https://API.OPENAI.COM.:443/v1", "not a url", "ftp://relay.example"} {
			account.Credentials["base_url"] = baseURL
			resolution := ResolveOpenAIServiceTierBilling(account, "priority", "default")
			require.True(t, resolution.Downgraded, baseURL)
			require.Equal(t, "default", resolution.Billing, baseURL)
		}
	})

	t.Run("openai apikey opt-in keeps outbound priority and ultrafast despite default echo", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			requested string
			observed  string
		}{
			{name: "priority", requested: "priority", observed: "default"},
			{name: "fast", requested: "fast", observed: "default"},
			{name: "ultrafast", requested: "ultrafast", observed: "default"},
			{name: "uppercase and whitespace default", requested: "priority", observed: " DEFAULT "},
		} {
			t.Run(tc.name, func(t *testing.T) {
				requested := tc.requested
				result := &OpenAIForwardResult{ServiceTier: &requested, UpstreamResponseServiceTier: tc.observed}
				account := &Account{
					Platform:    PlatformOpenAI,
					Type:        AccountTypeAPIKey,
					Credentials: map[string]any{"base_url": "https://relay.example/v1"},
					Extra:       map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
				}
				resolution := ApplyOpenAIServiceTierBillingResolution(account, result)
				require.False(t, resolution.Downgraded)
				require.Equal(t, tc.requested, resolution.Requested)
				require.Equal(t, "default", resolution.Observed)
				require.Equal(t, tc.requested, resolution.Billing)
				require.Same(t, &requested, result.ServiceTier)
			})
		}
	})

	t.Run("openai apikey opt-in still accepts explicit cheaper downgrades", func(t *testing.T) {
		cases := []struct {
			name      string
			requested string
			observed  string
			want      string
		}{
			{name: "priority to flex", requested: "priority", observed: "flex", want: "flex"},
			{name: "ultrafast to priority", requested: "ultrafast", observed: "priority", want: "priority"},
			{name: "ultrafast to flex", requested: "ultrafast", observed: "flex", want: "flex"},
			{name: "priority to standard", requested: "priority", observed: "standard", want: "standard"},
		}
		account := &Account{
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"base_url": "https://relay.example/v1"},
			Extra:       map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				requested := tc.requested
				result := &OpenAIForwardResult{ServiceTier: &requested, UpstreamResponseServiceTier: tc.observed}
				resolution := ApplyOpenAIServiceTierBillingResolution(account, result)
				require.True(t, resolution.Downgraded)
				require.Equal(t, tc.want, resolution.Billing)
				require.Equal(t, tc.want, *result.ServiceTier)
			})
		}
	})

	t.Run("openai apikey opt-in never promotes untiered or flex requests", func(t *testing.T) {
		account := &Account{
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"base_url": "https://relay.example/v1"},
			Extra:       map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
		}
		untiered := &OpenAIForwardResult{UpstreamResponseServiceTier: "priority"}
		res := ApplyOpenAIServiceTierBillingResolution(account, untiered)
		require.False(t, res.Downgraded)
		require.Empty(t, res.Billing)
		require.Nil(t, untiered.ServiceTier)

		flex := "flex"
		flexResult := &OpenAIForwardResult{ServiceTier: &flex, UpstreamResponseServiceTier: "default"}
		flexRes := ApplyOpenAIServiceTierBillingResolution(account, flexResult)
		require.False(t, flexRes.Downgraded)
		require.Equal(t, "flex", flexRes.Billing)
		require.Same(t, &flex, flexResult.ServiceTier)
	})

	t.Run("openai apikey disabled or malformed opt-in still downgrades default echo", func(t *testing.T) {
		for _, extra := range []map[string]any{
			nil,
			{},
			{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: false},
			{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: "true"},
		} {
			requested := "ultrafast"
			result := &OpenAIForwardResult{ServiceTier: &requested, UpstreamResponseServiceTier: "default"}
			resolution := ApplyOpenAIServiceTierBillingResolution(
				&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://relay.example/v1"}, Extra: extra},
				result,
			)
			require.True(t, resolution.Downgraded)
			require.Equal(t, "default", resolution.Billing)
			require.Equal(t, "default", *result.ServiceTier)
		}
	})

	t.Run("non-openai apikey ignores openai default-downgrade flag", func(t *testing.T) {
		requested := "priority"
		result := &OpenAIForwardResult{ServiceTier: &requested, UpstreamResponseServiceTier: "default"}
		resolution := ApplyOpenAIServiceTierBillingResolution(
			&Account{
				Platform: PlatformGrok,
				Type:     AccountTypeAPIKey,
				Extra:    map[string]any{OpenAIIgnoreDefaultServiceTierDowngradeExtraKey: true},
			},
			result,
		)
		require.True(t, resolution.Downgraded)
		require.Equal(t, "default", resolution.Billing)
		require.Equal(t, "default", *result.ServiceTier)
	})

	t.Run("anthropic standard speed rewrites fast", func(t *testing.T) {
		requested := "fast"
		result := &ForwardResult{ServiceTier: &requested, UpstreamResponseServiceTier: "standard"}
		require.True(t, ApplyForwardServiceTierBillingResolution(result).Downgraded)
		require.Equal(t, "standard", *result.ServiceTier)
	})

	t.Run("nil results are ignored", func(t *testing.T) {
		require.False(t, ApplyOpenAIServiceTierBillingResolution(nil, nil).Downgraded)
		require.False(t, ApplyForwardServiceTierBillingResolution(nil).Downgraded)
	})
}
