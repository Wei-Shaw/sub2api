//go:build integration

package repository

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/ent/schema/mixins"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// D163: production enforces a unique (order_id, action) audit index (migration
// 131). A remainder refund after a WeChat partial refund must not reuse the first
// refund's audit actions, and a failed attempt must leave the order retryable.
func TestRemainingBalanceRefundOnPostgresAuditIndex(t *testing.T) {
	ctx := context.Background()
	client := integrationEntClient
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	u := client.User.Create().SetEmail("remaining-refund-" + stamp + "@example.test").SetPasswordHash("test-only").SetBalance(20).SaveX(ctx)
	// An empty config cannot build a WeChat client, so the gateway call fails
	// before any network request.
	inst := client.PaymentProviderInstance.Create().SetProviderKey(payment.TypeWxpay).SetName("wx-" + stamp).SetConfig("{}").
		SetSupportedTypes("wxpay").SetEnabled(true).SetRefundEnabled(true).SaveX(ctx)
	order := client.PaymentOrder.Create().SetUserID(u.ID).SetUserEmail(u.Email).SetUserName("remaining").SetAmount(100).SetPayAmount(80).
		SetFeeRate(0).SetRechargeCode("REM-" + stamp).SetOutTradeNo("sub2_rem" + stamp).SetPaymentType(payment.TypeWxpay).
		SetPaymentTradeNo("wx_" + stamp).SetOrderType(payment.OrderTypeBalance).SetStatus(service.OrderStatusPartiallyRefunded).
		SetRefundAmount(80).SetRefundReason("first").SetProviderInstanceID(strconv.FormatInt(inst.ID, 10)).SetProviderKey(payment.TypeWxpay).
		SetClientIP("127.0.0.1").SetSrcHost("test").SetPaidAt(time.Now()).SetExpiresAt(time.Now().Add(time.Hour)).SaveX(ctx)
	oid := strconv.FormatInt(order.ID, 10)
	client.PaymentAuditLog.Create().SetOrderID(oid).SetAction("REFUND_PENDING").SetOperator("admin").
		SetDetail(`{"refundID":"first","refundAmount":80,"reason":"first","force":false,"deductionHeld":true,"deductionType":"balance","balanceDeducted":80,"subDaysDeducted":0}`).SaveX(ctx)
	client.PaymentAuditLog.Create().SetOrderID(oid).SetAction("REFUND_SUCCESS").SetOperator("admin").
		SetDetail(`{"refundAmount":80,"reason":"first","balanceDeducted":80,"force":false}`).SaveX(ctx)
	t.Cleanup(func() {
		clean := mixins.SkipSoftDelete(context.Background())
		_, _ = client.PaymentAuditLog.Delete().Where(paymentauditlog.OrderIDEQ(oid)).Exec(clean)
		_ = client.PaymentOrder.DeleteOneID(order.ID).Exec(clean)
		_ = client.PaymentProviderInstance.DeleteOneID(inst.ID).Exec(clean)
		_ = client.User.DeleteOneID(u.ID).Exec(clean)
	})

	svc := service.NewPaymentService(client, payment.NewRegistry(), payment.NewDefaultLoadBalancer(client, nil), nil, nil, nil, NewUserRepository(client, integrationDB), nil, nil)
	for attempt := 1; attempt <= 2; attempt++ {
		plan, early, err := svc.PrepareRefund(ctx, order.ID, 20, "finish refund", false, true)
		require.NoError(t, err)
		require.Nil(t, early)
		result, err := svc.ExecuteRefund(ctx, plan)
		require.NoError(t, err)
		require.False(t, result.Success)

		reloaded := client.PaymentOrder.GetX(ctx, order.ID)
		require.Equal(t, service.OrderStatusPartiallyRefunded, reloaded.Status)
		require.Equal(t, 80.0, reloaded.RefundAmount)
		require.Equal(t, 20.0, client.User.GetX(ctx, u.ID).Balance)
	}

	actions := map[string]int{}
	for _, a := range client.PaymentAuditLog.Query().Where(paymentauditlog.OrderIDEQ(oid)).AllX(ctx) {
		name, _, _ := strings.Cut(a.Action, ":")
		actions[name]++
	}
	require.Equal(t, map[string]int{"REFUND_PENDING": 1, "REFUND_SUCCESS": 1, "REMAINING_REFUND_PENDING": 2, "REMAINING_REFUND_FAILED": 2}, actions)
}

// A first refund whose gateway call fails is restored to COMPLETED and can be
// retried; every attempt must keep its own audit row under the unique index.
func TestFirstRefundRetryOnPostgresAuditIndex(t *testing.T) {
	ctx := context.Background()
	client := integrationEntClient
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	u := client.User.Create().SetEmail("first-refund-" + stamp + "@example.test").SetPasswordHash("test-only").SetBalance(100).SaveX(ctx)
	inst := client.PaymentProviderInstance.Create().SetProviderKey(payment.TypeWxpay).SetName("wx-first-" + stamp).SetConfig("{}").
		SetSupportedTypes("wxpay").SetEnabled(true).SetRefundEnabled(true).SaveX(ctx)
	order := client.PaymentOrder.Create().SetUserID(u.ID).SetUserEmail(u.Email).SetUserName("first").SetAmount(100).SetPayAmount(80).
		SetFeeRate(0).SetRechargeCode("FIRST-" + stamp).SetOutTradeNo("sub2_first" + stamp).SetPaymentType(payment.TypeWxpay).
		SetPaymentTradeNo("wx_first_" + stamp).SetOrderType(payment.OrderTypeBalance).SetStatus(service.OrderStatusCompleted).
		SetProviderInstanceID(strconv.FormatInt(inst.ID, 10)).SetProviderKey(payment.TypeWxpay).
		SetClientIP("127.0.0.1").SetSrcHost("test").SetPaidAt(time.Now()).SetExpiresAt(time.Now().Add(time.Hour)).SaveX(ctx)
	oid := strconv.FormatInt(order.ID, 10)
	t.Cleanup(func() {
		clean := mixins.SkipSoftDelete(context.Background())
		_, _ = client.PaymentAuditLog.Delete().Where(paymentauditlog.OrderIDEQ(oid)).Exec(clean)
		_ = client.PaymentOrder.DeleteOneID(order.ID).Exec(clean)
		_ = client.PaymentProviderInstance.DeleteOneID(inst.ID).Exec(clean)
		_ = client.User.DeleteOneID(u.ID).Exec(clean)
	})

	svc := service.NewPaymentService(client, payment.NewRegistry(), payment.NewDefaultLoadBalancer(client, nil), nil, nil, nil, NewUserRepository(client, integrationDB), nil, nil)
	for attempt := 1; attempt <= 2; attempt++ {
		plan, early, err := svc.PrepareRefund(ctx, order.ID, 0, "refund", false, true)
		require.NoError(t, err)
		require.Nil(t, early)
		result, err := svc.ExecuteRefund(ctx, plan)
		require.NoError(t, err)
		require.False(t, result.Success)
		require.Contains(t, result.Warning, "rolled back")

		require.Equal(t, service.OrderStatusCompleted, client.PaymentOrder.GetX(ctx, order.ID).Status)
		require.Equal(t, 100.0, client.User.GetX(ctx, u.ID).Balance)
	}

	actions := map[string]int{}
	for _, a := range client.PaymentAuditLog.Query().Where(paymentauditlog.OrderIDEQ(oid)).AllX(ctx) {
		name, _, _ := strings.Cut(a.Action, ":")
		actions[name]++
	}
	require.Equal(t, map[string]int{"REFUND_GATEWAY_FAILED": 2}, actions)
}
