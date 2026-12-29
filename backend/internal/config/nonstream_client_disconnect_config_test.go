package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoad_DefaultNonStreamClientDisconnectTimeout(t *testing.T) {
	resetViperWithJWTSecret(t)
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, 1800, cfg.Gateway.NonStreamClientDisconnectTimeout)
	// 流式的后台存活时间不受影响。
	require.Equal(t, 180, cfg.Gateway.StreamDataIntervalTimeout)
}

func TestValidate_NonStreamClientDisconnectTimeout(t *testing.T) {
	cases := []struct {
		name    string
		value   int
		wantErr string
	}{
		{name: "disabled", value: 0},
		{name: "minimum", value: 30},
		{name: "default", value: 1800},
		{name: "maximum", value: 3600},
		{name: "negative", value: -1, wantErr: "gateway.non_stream_client_disconnect_timeout must be non-negative"},
		{name: "too small", value: 29, wantErr: "gateway.non_stream_client_disconnect_timeout must be 0 or between 30-3600 seconds"},
		{name: "too large", value: 3601, wantErr: "gateway.non_stream_client_disconnect_timeout must be 0 or between 30-3600 seconds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetViperWithJWTSecret(t)
			cfg, err := Load()
			require.NoError(t, err)
			cfg.Gateway.NonStreamClientDisconnectTimeout = tc.value
			err = cfg.Validate()
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tc.wantErr)
		})
	}
}
