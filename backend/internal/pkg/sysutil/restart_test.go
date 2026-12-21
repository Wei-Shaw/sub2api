//go:build unit

package sysutil

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRestartServiceUsesSupervisorHookWhenRegistered(t *testing.T) {
	t.Cleanup(func() { SetSupervisorReloadFunc(nil) })

	var called atomic.Int32
	SetSupervisorReloadFunc(func() error {
		called.Add(1)
		return nil
	})
	require.True(t, HasSupervisorReload())
	require.NoError(t, RestartService())
	require.Equal(t, int32(1), called.Load())

	wantErr := errors.New("reload pipe closed")
	SetSupervisorReloadFunc(func() error { return wantErr })
	require.ErrorIs(t, RestartService(), wantErr)
}
