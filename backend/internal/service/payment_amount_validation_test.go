//go:build unit

package service

import (
	"context"
	"math"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func TestPaymentOrderAmountDecimalBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		expected float64
		paid     float64
		currency string
		wantErr  bool
	}{
		{"ten plus one cent", 10, 10.01, "CNY", false},
		{"twenty plus one cent", 20, 20.01, "CNY", false},
		{"twenty minus one cent", 20, 19.99, "CNY", false},
		{"two cents rejected", 10, 10.02, "CNY", true},
		{"three decimal tolerance", 10, 10.0005, "KWD", false},
		{"three decimal above tolerance", 10, 10.00051, "KWD", true},
		{"nan rejected", 10, math.NaN(), "CNY", true},
		{"infinity rejected", 10, math.Inf(1), "CNY", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			order := &dbent.PaymentOrder{PayAmount: tc.expected, ProviderSnapshot: map[string]any{"schema_version": 2, "currency": tc.currency}}
			err := (&PaymentService{}).validateOrderPaymentAmount(context.Background(), order, "TEST_TRADE", tc.paid, payment.TypeAlipay)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestRecordedEasyPayAmountDoesNotApplyAnotherAdjustment(t *testing.T) {
	t.Parallel()
	order := &dbent.PaymentOrder{PayAmount: 10.03, PaymentTradeNo: "TEST_RECORDED_TRADE", Status: OrderStatusCompleted}

	require.NoError(t, validateRecordedEasyPayAmount(order, "TEST_RECORDED_TRADE", 10.03))
	require.Error(t, validateRecordedEasyPayAmount(order, "TEST_RECORDED_TRADE", 10.06))
	require.Error(t, validateRecordedEasyPayAmount(order, "TEST_RECORDED_TRADE", 10.02))
	require.Error(t, validateRecordedEasyPayAmount(order, "TEST_OTHER_TRADE", 10.03))
	require.Error(t, validateRecordedEasyPayAmount(order, "", 10.03))
}

func TestRecordedEasyPayTradeNumberEqualToOrderReferenceRemainsImmutable(t *testing.T) {
	t.Parallel()
	order := &dbent.PaymentOrder{
		PayAmount: 10.02, PaymentTradeNo: "EXAMPLE-ORDER", OutTradeNo: "EXAMPLE-ORDER", Status: OrderStatusCompleted,
	}
	require.NoError(t, validateRecordedEasyPayAmount(order, "EXAMPLE-ORDER", 10.02))
	for _, tradeNo := range []string{"EXAMPLE-OTHER-TRADE", "example-order", ""} {
		require.ErrorContains(t, validateRecordedEasyPayAmount(order, tradeNo, 10.02), "trade_no mismatch")
	}
}
