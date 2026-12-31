package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestClampDeepSeekChatTemperature(t *testing.T) {
	// platform=deepseek 直接命中（如 sub2api 账号 DeepSeek-magpie-Bailian）。
	deepSeekAccount := &Account{Platform: PlatformDeepseek, Type: AccountTypeAPIKey}
	otherOpenAI := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "http://upstream.example"},
	}

	t.Run("clamps_out_of_range", func(t *testing.T) {
		body := []byte(`{"model":"deepseek-v4.1-flash","temperature":2,"messages":[]}`)
		clamped := clampDeepSeekChatTemperature(deepSeekAccount, body)
		require.Equal(t, deepSeekChatTemperatureMax, gjson.GetBytes(clamped, "temperature").Float())

		negative := []byte(`{"model":"deepseek-v4.1-flash","temperature":-0.1,"messages":[]}`)
		clamped = clampDeepSeekChatTemperature(deepSeekAccount, negative)
		require.Equal(t, float64(0), gjson.GetBytes(clamped, "temperature").Float())
	})

	t.Run("keeps_in_range_untouched", func(t *testing.T) {
		for _, in := range []string{"0", "0.7", "1", "1.99"} {
			body := []byte(`{"model":"deepseek-v4.1-flash","temperature":` + in + `,"messages":[]}`)
			require.Equal(t, body, clampDeepSeekChatTemperature(deepSeekAccount, body),
				"temperature %s should pass through byte-identical", in)
		}
	})

	t.Run("absent_or_non_numeric_temperature_untouched", func(t *testing.T) {
		absent := []byte(`{"model":"deepseek-v4.1-flash","messages":[]}`)
		require.Equal(t, absent, clampDeepSeekChatTemperature(deepSeekAccount, absent))

		str := []byte(`{"model":"deepseek-v4.1-flash","temperature":"2","messages":[]}`)
		require.Equal(t, str, clampDeepSeekChatTemperature(deepSeekAccount, str))
	})

	t.Run("non_deepseek_upstream_untouched", func(t *testing.T) {
		body := []byte(`{"model":"gpt-6.2-sol","temperature":2,"messages":[]}`)
		require.Equal(t, body, clampDeepSeekChatTemperature(otherOpenAI, body))
	})

	t.Run("nil_account_untouched", func(t *testing.T) {
		body := []byte(`{"model":"deepseek-v4.1-flash","temperature":2,"messages":[]}`)
		require.Equal(t, body, clampDeepSeekChatTemperature(nil, body))
	})
}
