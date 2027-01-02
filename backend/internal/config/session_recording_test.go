package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSessionRecordingOptIn(t *testing.T) {
	resetViperWithJWTSecret(t)
	cfg, err := Load()
	require.NoError(t, err)
	require.False(t, cfg.Gateway.SessionRecording.Enabled)
	require.Equal(t, 7, cfg.Gateway.SessionRecording.RetentionDays)
	require.Equal(t, 1024, cfg.Gateway.SessionRecording.MaxStorageMB)
	cfg.Gateway.SessionRecording.Enabled = true
	cfg.Totp.EncryptionKeyConfigured = false
	require.ErrorContains(t, cfg.Validate(), "persistent totp.encryption_key")
	cfg.Totp.EncryptionKeyConfigured = true
	cfg.Totp.EncryptionKey = strings.Repeat("a", 64)
	require.NoError(t, cfg.Validate())
	cfg.Gateway.SessionRecording.GroupIDs = []int64{-1}
	require.ErrorContains(t, cfg.Validate(), "group_ids")
}

func TestSessionRecordingEnv(t *testing.T) {
	resetViperWithJWTSecret(t)
	t.Setenv("GATEWAY_SESSION_RECORDING_ENABLED", "true")
	t.Setenv("GATEWAY_SESSION_RECORDING_GROUP_IDS", "12,34")
	t.Setenv("TOTP_ENCRYPTION_KEY", strings.Repeat("b", 64))
	cfg, err := Load()
	require.NoError(t, err)
	require.True(t, cfg.Gateway.SessionRecording.Enabled)
	require.Equal(t, []int64{12, 34}, cfg.Gateway.SessionRecording.GroupIDs)
}
