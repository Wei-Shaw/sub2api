//go:build unit

package service

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/payment/provider"
	"github.com/stretchr/testify/require"
)

type aiPayStub struct {
	paymentOrderLifecycleQueryProvider
	refundCalls  int
	refundStatus string
	queryStatus  string
	lastRefund   payment.RefundRequest
}

func (p *aiPayStub) MerchantIdentityMetadata() map[string]string {
	return map[string]string{"app_id": "app", "seller_id": "seller"}
}
func (p *aiPayStub) Refund(_ context.Context, r payment.RefundRequest) (*payment.RefundResponse, error) {
	p.refundCalls++
	p.lastRefund = r
	if p.refundStatus == "" {
		return nil, context.DeadlineExceeded
	}
	return &payment.RefundResponse{Status: p.refundStatus, RefundID: provider.AIPayRefundID(r.OrderID, r.Amount)}, nil
}
func (p *aiPayStub) QueryRefund(_ context.Context, r payment.RefundQueryRequest) (*payment.RefundResponse, error) {
	if r.Amount != p.lastRefund.Amount || r.TradeNo != p.lastRefund.TradeNo || r.OrderID != p.lastRefund.OrderID {
		return nil, errors.New("refund identity mismatch")
	}
	return &payment.RefundResponse{Status: p.queryStatus, RefundID: r.RefundID}, nil
}

func aiPayFixture(t *testing.T) (*PaymentService, *dbent.PaymentOrder, *aiPayStub, *User) {
	t.Helper()
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	ensurePaymentAuditOrderActionUniqueIndex(t, ctx, client)
	inst, err := client.PaymentProviderInstance.Create().SetName("test").SetConfig("{}").SetProviderKey(payment.TypeAIPay).SetSupportedTypes(payment.TypeAIPay).SetEnabled(true).SetRefundEnabled(true).Save(ctx)
	require.NoError(t, err)
	id := strconv.FormatInt(inst.ID, 10)
	snap := buildPaymentOrderProviderSnapshot(&payment.InstanceSelection{ProviderKey: payment.TypeAIPay, InstanceID: id, Config: map[string]string{"appId": "app", "sellerId": "seller"}}, CreateOrderRequest{})
	o := createPaymentFulfillmentSubscriptionOrder(t, ctx, client, OrderStatusPending, time.Now())
	o, err = client.PaymentOrder.UpdateOneID(o.ID).ClearPaidAt().SetPaymentType(payment.TypeAIPay).SetOrderType(payment.OrderTypeBalance).ClearPlanID().SetPaymentTradeNo("").SetProviderKey(payment.TypeAIPay).SetProviderInstanceID(id).SetProviderSnapshot(snap).SetAmount(10).SetPayAmount(5).Save(ctx)
	require.NoError(t, err)
	user := &User{ID: o.UserID, Email: o.UserEmail}
	repo := &mockUserRepo{getByIDUser: user}
	repo.updateBalanceFn = func(_ context.Context, id int64, amount float64) error {
		require.Equal(t, o.UserID, id)
		user.Balance += amount
		return nil
	}
	repo.deductAvailableBalanceFn = func(_ context.Context, id int64, amount float64) (float64, error) {
		require.Equal(t, o.UserID, id)
		user.Balance -= amount
		return amount, nil
	}
	redeem := NewRedeemService(&paymentFulfillmentRedeemRepo{}, repo, nil, nil, nil, client, nil, nil)
	svc := &PaymentService{entClient: client, userRepo: repo, redeemService: redeem, loadBalancer: &captureLoadBalancer{}}
	stub := &aiPayStub{paymentOrderLifecycleQueryProvider: paymentOrderLifecycleQueryProvider{key: payment.TypeAIPay}}
	stub.resp = &payment.QueryOrderResponse{Status: payment.ProviderStatusPaid, TradeNo: "trade", Amount: 5, Metadata: stub.MerchantIdentityMetadata()}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, stub))
	return svc, o, stub, user
}

func TestAIPayQueryRecoveryAndReplay(t *testing.T) {
	ctx := context.Background()
	s, o, stub, user := aiPayFixture(t)
	_, err := s.VerifyOrderByOutTradeNo(ctx, o.OutTradeNo, o.UserID+1)
	require.Error(t, err)
	require.Zero(t, stub.queryCalls)
	stub.resp.Amount = 4.99
	require.Equal(t, checkPaidResultQueryFailed, s.reconcilePaid(ctx, o))
	require.Zero(t, user.Balance)
	stub.resp.Amount = 5
	n, err := s.ReconcilePendingPaymentOrders(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, 10.0, user.Balance)
	for i := 0; i < 3; i++ {
		require.NoError(t, s.confirmPayment(ctx, o.ID, "trade", 5, "aipay", stub.MerchantIdentityMetadata()))
	}
	require.Error(t, s.confirmPayment(ctx, o.ID, "other", 5, "aipay", stub.MerchantIdentityMetadata()))
	require.Equal(t, 10.0, user.Balance)
	for _, action := range []string{"ORDER_PAID", "RECHARGE_SUCCESS"} {
		rows, err := s.entClient.PaymentAuditLog.Query().Where(paymentauditlog.ActionEQ(action)).All(ctx)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.NotContains(t, rows[0].Detail, o.RechargeCode)
	}
}

func TestAIPayCancelAndUnknownStatus(t *testing.T) {
	ctx := context.Background()
	s, o, stub, user := aiPayFixture(t)
	stub.queryErr = context.DeadlineExceeded
	_, err := s.CancelOrder(ctx, o.ID, o.UserID)
	require.Error(t, err)
	require.Zero(t, stub.cancelCalls)
	stub.queryErr = nil
	stub.resp.Status = payment.ProviderStatusFailed
	got, err := s.VerifyOrderByOutTradeNo(ctx, o.OutTradeNo, o.UserID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCancelled, got.Status)
	require.Zero(t, user.Balance)
	require.NoError(t, s.confirmPayment(ctx, o.ID, "trade", 5, "aipay", stub.MerchantIdentityMetadata()))
	require.Equal(t, 10.0, user.Balance)
}

func TestAIPayInterruptedFulfillmentRequiresPaidEvidence(t *testing.T) {
	ctx := context.Background()
	s, o, _, user := aiPayFixture(t)
	stale := time.Now().Add(-time.Hour)
	_, err := s.entClient.PaymentOrder.UpdateOneID(o.ID).SetStatus(OrderStatusFailed).SetUpdatedAt(stale).Save(ctx)
	require.NoError(t, err)
	require.NoError(t, s.recoverAIPayFulfillment(ctx))
	require.Zero(t, user.Balance)
	_, err = s.entClient.PaymentOrder.UpdateOneID(o.ID).SetPaidAt(stale).SetPaymentTradeNo("trade").SetUpdatedAt(stale).Save(ctx)
	require.NoError(t, err)
	require.NoError(t, s.recoverAIPayFulfillment(ctx))
	require.NoError(t, s.recoverAIPayFulfillment(ctx))
	require.Equal(t, 10.0, user.Balance)
}

func TestAIPayRefundRecovery(t *testing.T) {
	for _, status := range []string{payment.ProviderStatusSuccess, payment.ProviderStatusFailed} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			s, o, stub, user := aiPayFixture(t)
			require.NoError(t, s.confirmPayment(ctx, o.ID, "trade", 5, "aipay", stub.MerchantIdentityMetadata()))
			for _, bad := range []float64{10.01, 0.001, -1} {
				_, _, err := s.PrepareRefund(ctx, o.ID, bad, "", false, true)
				require.Error(t, err)
			}
			plan, _, err := s.PrepareRefund(ctx, o.ID, 4, "", false, true)
			require.NoError(t, err)
			result, err := s.ExecuteRefund(ctx, plan)
			require.NoError(t, err)
			require.False(t, result.Success)
			require.Equal(t, 6.0, user.Balance)
			require.Equal(t, "2.00", stub.lastRefund.Amount)
			_, err = s.ExecuteRefund(ctx, plan)
			require.Error(t, err)
			require.Equal(t, 1, stub.refundCalls)
			stub.queryStatus = payment.ProviderStatusPending
			_, err = s.QueryAndFinalizeRefund(ctx, o.ID)
			require.NoError(t, err)
			require.Equal(t, 6.0, user.Balance)
			stub.queryStatus = status
			result, err = s.QueryAndFinalizeRefund(ctx, o.ID)
			require.NoError(t, err)
			require.Equal(t, status == payment.ProviderStatusSuccess, result.Success)
			_, err = s.QueryAndFinalizeRefund(ctx, o.ID)
			require.Error(t, err)
			expected := 6.0
			if status == payment.ProviderStatusFailed {
				expected = 10
			}
			require.Equal(t, expected, user.Balance)
		})
	}
}

func TestAIPaySettingsOffAndEncrypted(t *testing.T) {
	ctx := context.Background()
	settings := &paymentConfigSettingRepoStub{values: map[string]string{SettingPaymentEnabled: "true"}}
	client := newPaymentConfigServiceTestClient(t)
	key := []byte(webhookProviderTestEncryptionKey)
	cfg := NewPaymentConfigService(client, settings, key)
	req := CreateProviderInstanceRequest{ProviderKey: payment.TypeAIPay, Name: "test", SupportedTypes: []string{"aipay"}, Config: map[string]string{"privateKey": "test-secret", "publicKey": "test-public", "sellerId": "seller", "appId": "app"}}
	inst, err := cfg.CreateProviderInstance(ctx, req)
	require.NoError(t, err)
	require.NotContains(t, inst.Config, "test-secret")
	clear, err := payment.NewDefaultLoadBalancer(client, key).GetInstanceConfig(ctx, inst.ID)
	require.NoError(t, err)
	require.Equal(t, req.Config, clear)
	masked, err := cfg.ListProviderInstancesWithConfig(ctx)
	require.NoError(t, err)
	require.NotContains(t, masked[0].Config, "privateKey")
	require.NotContains(t, masked[0].Config, "publicKey")
	_, err = client.PaymentProviderInstance.UpdateOneID(inst.ID).SetEnabled(true).Save(ctx)
	require.NoError(t, err)
	limits, err := cfg.GetAvailableMethodLimits(ctx)
	require.NoError(t, err)
	require.NotContains(t, limits.Methods, "aipay")
	settings.values[SettingEnabledPaymentTypes] = "aipay"
	limits, err = cfg.GetAvailableMethodLimits(ctx)
	require.NoError(t, err)
	require.Contains(t, limits.Methods, "aipay")
	require.Error(t, validateAIPayTypes("easypay", "aipay"))
	require.Error(t, validateAIPayTypes("aipay", "alipay"))
	_, err = NewPaymentConfigService(client, settings, nil).CreateProviderInstance(ctx, req)
	require.Error(t, err)
}
