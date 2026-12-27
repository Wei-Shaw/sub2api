//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateWebSearchConfig_AcceptsSearchAPI(t *testing.T) {
	cfg := &WebSearchEmulationConfig{
		Enabled:   true,
		Providers: []WebSearchProviderConfig{{Type: "searchapi", QuotaLimit: int64Ptr(1000)}},
	}
	require.NoError(t, validateWebSearchConfig(cfg))
}
