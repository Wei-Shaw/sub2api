package admin

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEstimatedPricesValidateBeforeStorage(t *testing.T) {
	p := []sessionPrice{{Prefix: " Sample ", Input: 2, Output: 1}}
	require.True(t, validPrices(p))
	require.Equal(t, "sample", p[0].Prefix)
	require.False(t, validPrices(append(p, sessionPrice{Prefix: "SAMPLE"})))
	require.False(t, validPrices([]sessionPrice{{Prefix: "sample", Cached: -1}}))
	require.False(t, validPrices(nil))
	require.True(t, validPrices([]sessionPrice{}))
}
