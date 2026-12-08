//go:build unit

package service

import (
	"context"
	"strconv"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func countRefundAuditsWithPrefixForTest(t *testing.T, ctx context.Context, client *dbent.Client, orderID int64, action string) int {
	t.Helper()
	n, err := client.PaymentAuditLog.Query().
		Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(orderID, 10)), paymentauditlog.Or(
			paymentauditlog.ActionEQ(action), paymentauditlog.ActionHasPrefix(action+":"))).
		Count(ctx)
	require.NoError(t, err)
	return n
}

// Migration 131 makes (order_id, action) unique. A first refund that went
// pending and then failed must still be retryable, and the retry must be able
// to go pending and fail again without hitting the index.
func TestFirstRefundRetryAfterPendingFailureWithAuditIndex(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	_, err := client.ExecContext(ctx, "CREATE UNIQUE INDEX IF NOT EXISTS idx_payment_audit_logs_order_action_uniq ON payment_audit_logs(order_id, action)")
	require.NoError(t, err)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "retry-audit")

	wallet := &refundHoldWallet{balance: 100}
	prov := &pendingRefundProviderTestDouble{queryStatus: payment.ProviderStatusFailed}
	restore := replacePaymentProviderFactoryForTest(t, prov)
	defer restore()
	svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: wallet.repo(order.UserID)}

	attempt := func(queryStatus string) *RefundResult {
		t.Helper()
		prov.queryStatus = queryStatus
		plan, early, err := svc.PrepareRefund(ctx, order.ID, 0, "retry", false, true)
		require.NoError(t, err)
		require.Nil(t, early)
		result, err := svc.ExecuteRefund(ctx, plan)
		require.NoError(t, err)
		require.Contains(t, result.Warning, "pending confirmation")
		reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
		require.NoError(t, err)
		require.Equal(t, OrderStatusRefundPending, reloaded.Status)
		require.Zero(t, wallet.balance, "deduction is held while pending")
		result, err = svc.QueryAndFinalizeRefund(ctx, order.ID)
		require.NoError(t, err)
		return result
	}

	for i := 0; i < 2; i++ {
		result := attempt(payment.ProviderStatusFailed)
		require.False(t, result.Success)
		reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
		require.NoError(t, err)
		require.Equal(t, OrderStatusRefundFailed, reloaded.Status)
		require.Equal(t, 100.0, wallet.balance, "failed attempt returns the held deduction")
	}

	result := attempt(payment.ProviderStatusSuccess)
	require.True(t, result.Success)
	reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusRefunded, reloaded.Status)
	require.Zero(t, wallet.balance)
	require.Equal(t, 3, wallet.deductCalls)
	require.Equal(t, 2, wallet.restoreCalls)
	require.Equal(t, 3, prov.refundCalls)

	require.Equal(t, 3, countRefundAuditsWithPrefixForTest(t, ctx, client, order.ID, "REFUND_PENDING"))
	require.Equal(t, 2, countRefundAuditsWithPrefixForTest(t, ctx, client, order.ID, "REFUND_FAILED"))
	require.Equal(t, 1, countRefundAuditsWithPrefixForTest(t, ctx, client, order.ID, "REFUND_SUCCESS"))
}
