package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSystemOneDiscoveryUsesConfiguredOwnership(t *testing.T) {
	account := func(platform, pattern string) Account {
		return Account{Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"model_mapping": map[string]any{pattern: "private"},
		}}
	}
	native := account(PlatformTypeSafe, "public")
	other := account(PlatformOpenAI, "public")
	// A temporarily unavailable account still contributes to the ownership
	// decision, so a mixed pool cannot be advertised as System One.
	catalog := CompositeModelCatalog{native: []*Account{&native}, claimants: []Account{native, other}}
	require.False(t, catalog.SupportsSystemOne("public"))
	catalog.claimants[1] = account(PlatformOpenAI, "pub*")
	require.True(t, catalog.SupportsSystemOne("public"))
	catalog.claimants[1] = account(PlatformOllamaCloud, "public")
	require.True(t, catalog.SupportsSystemOne("public"))
	// If only the wildcard account is available, it cannot satisfy an
	// explicit claim by a different account.
	wildcard := account(PlatformTypeSafe, "pub*")
	catalog.native = []*Account{&wildcard}
	catalog.claimants = []Account{wildcard, native}
	require.False(t, catalog.SupportsSystemOne("public"))
}
