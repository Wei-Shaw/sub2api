//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func TestEasyPayAdjustmentConfigValidatedForDisabledInstances(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	svc := &PaymentConfigService{entClient: client, encryptionKey: []byte("0123456789abcdef0123456789abcdef")}

	for _, invalid := range []string{"-0.01", "0.001", "1.00", "NaN", "Inf", "invalid"} {
		_, err := svc.CreateProviderInstance(ctx, CreateProviderInstanceRequest{
			ProviderKey: payment.TypeEasyPay, Name: "TEST_EASYPAY", Config: map[string]string{"maxAmountAdjustment": invalid},
		})
		require.ErrorContains(t, err, "maxAmountAdjustment")
	}
	instance, err := svc.CreateProviderInstance(ctx, CreateProviderInstanceRequest{
		ProviderKey: payment.TypeEasyPay, Name: "TEST_EASYPAY", Config: map[string]string{"maxAmountAdjustment": "0.03"},
	})
	require.NoError(t, err)

	_, err = svc.UpdateProviderInstance(ctx, instance.ID, UpdateProviderInstanceRequest{Config: map[string]string{"maxAmountAdjustment": "0.001"}})
	require.ErrorContains(t, err, "maxAmountAdjustment")
	unchanged, err := client.PaymentProviderInstance.Get(ctx, instance.ID)
	require.NoError(t, err)
	config, err := svc.decryptConfig(unchanged.Config)
	require.NoError(t, err)
	require.Equal(t, "0.03", config["maxAmountAdjustment"])

	updated, err := svc.UpdateProviderInstance(ctx, instance.ID, UpdateProviderInstanceRequest{Config: map[string]string{"maxAmountAdjustment": "0"}})
	require.NoError(t, err)
	config, err = svc.decryptConfig(updated.Config)
	require.NoError(t, err)
	require.Equal(t, "0", config["maxAmountAdjustment"])
}
