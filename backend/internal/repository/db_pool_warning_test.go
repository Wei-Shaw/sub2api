package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestDBPoolMaxConnectionsWarning(t *testing.T) {
	tests := []struct {
		name      string
		cfg       *config.Config
		wantWarn  bool
		wantParts []string
	}{
		{
			name:      "default pool of 256 exceeds the stock limit",
			cfg:       &config.Config{Database: config.DatabaseConfig{MaxOpenConns: 256}},
			wantWarn:  true,
			wantParts: []string{"max_open_conns=256", "max_connections=100", "POSTGRES_MAX_CONNECTIONS"},
		},
		{
			name:      "one above the stock limit warns",
			cfg:       &config.Config{Database: config.DatabaseConfig{MaxOpenConns: 101}},
			wantWarn:  true,
			wantParts: []string{"max_open_conns=101", "max_connections=100", "POSTGRES_MAX_CONNECTIONS"},
		},
		{
			name:     "exactly the stock limit does not warn",
			cfg:      &config.Config{Database: config.DatabaseConfig{MaxOpenConns: 100}},
			wantWarn: false,
		},
		{
			name:     "zero pool does not warn",
			cfg:      &config.Config{Database: config.DatabaseConfig{MaxOpenConns: 0}},
			wantWarn: false,
		},
		{
			name:     "nil config does not warn",
			cfg:      nil,
			wantWarn: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, ok := dbPoolMaxConnectionsWarning(tt.cfg)
			require.Equal(t, tt.wantWarn, ok)
			if !tt.wantWarn {
				require.Empty(t, msg)
				require.NotPanics(t, func() { warnDBPoolMaxConnections(tt.cfg) })
				return
			}
			for _, part := range tt.wantParts {
				require.Contains(t, msg, part)
			}
		})
	}
}
