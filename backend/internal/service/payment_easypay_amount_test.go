//go:build unit

package service

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

type easyPayAmountFixture struct {
	ctx            context.Context
	client         *dbent.Client
	service        *PaymentService
	order          *dbent.PaymentOrder
	config         map[string]string
	queryAmount    atomic.Value
	queryTradeNo   atomic.Value
	queryCalls     atomic.Int32
	redeemRepo     *paymentFulfillmentRedeemRepo
	balanceUpdates int
}

func newEasyPayAmountFixture(t *testing.T, expected float64, maxAdjustment string) *easyPayAmountFixture {
	t.Helper()
	f := &easyPayAmountFixture{
		ctx:        context.Background(),
		client:     newPaymentConfigServiceTestClient(t),
		redeemRepo: &paymentFulfillmentRedeemRepo{},
	}
	f.queryAmount.Store(fmt.Sprintf("%.2f", expected))
	f.queryTradeNo.Store("EXAMPLE-TAIL-TRADE")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.queryCalls.Add(1)
		q := r.URL.Query()
		if r.URL.Path != "/api.php" || q.Get("act") != "order" || q.Get("pid") != "EXAMPLE-MERCHANT" || q.Get("key") != "example-payment-key" || q.Get("out_trade_no") != "EXAMPLE-TAIL-ORDER" {
			t.Error("upstream query must use the order-bound merchant and order reference")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":         1,
			"pid":          "EXAMPLE-MERCHANT",
			"out_trade_no": "EXAMPLE-TAIL-ORDER",
			"trade_no":     f.queryTradeNo.Load().(string),
			"money":        f.queryAmount.Load().(string),
			"status":       1,
		})
	}))
	t.Cleanup(server.Close)
	f.config = map[string]string{
		"pid":       "EXAMPLE-MERCHANT",
		"pkey":      "example-payment-key",
		"apiBase":   server.URL,
		"notifyUrl": "https://merchant.example.invalid/notify",
		"returnUrl": "https://merchant.example.invalid/return",
	}
	if maxAdjustment != "" {
		f.config["maxAmountAdjustment"] = maxAdjustment
	}
	instance, err := f.client.PaymentProviderInstance.Create().
		SetProviderKey(payment.TypeEasyPay).
		SetName("Example tail payment instance").
		SetConfig(encryptWebhookProviderConfig(t, f.config)).
		SetSupportedTypes(payment.TypeAlipay).
		SetPaymentMode("redirect").
		SetEnabled(true).
		Save(f.ctx)
	require.NoError(t, err)
	user, err := f.client.User.Create().
		SetEmail("tail-test@example.invalid").
		SetPasswordHash("example-password-hash").
		SetUsername("example-tail-user").
		SetBalance(0).
		Save(f.ctx)
	require.NoError(t, err)
	instanceID := strconv.FormatInt(instance.ID, 10)
	f.order, err = f.client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(expected).
		SetPayAmount(expected).
		SetFeeRate(0).
		SetRechargeCode("EXAMPLE-TAIL-REDEEM").
		SetOutTradeNo("EXAMPLE-TAIL-ORDER").
		SetPaymentType(payment.TypeAlipay).
		SetPaymentTradeNo("").
		SetProviderInstanceID(instanceID).
		SetProviderKey(payment.TypeEasyPay).
		SetProviderSnapshot(buildPaymentOrderProviderSnapshot(&payment.InstanceSelection{
			InstanceID: instanceID, ProviderKey: payment.TypeEasyPay, Config: f.config, PaymentMode: "redirect",
		}, CreateOrderRequest{})).
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusPending).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetClientIP("127.0.0.1").
		SetSrcHost("merchant.example.invalid").
		Save(f.ctx)
	require.NoError(t, err)
	userRepo := &mockUserRepo{getByIDUser: &User{
		ID: user.ID, Email: user.Email, Username: user.Username,
	}}
	userRepo.updateBalanceFn = func(ctx context.Context, userID int64, amount float64) error {
		tx := dbent.TxFromContext(ctx)
		require.NotNil(t, tx, "balance credit must use the redemption transaction")
		if err := tx.User.UpdateOneID(userID).AddBalance(amount).Exec(ctx); err != nil {
			return err
		}
		f.balanceUpdates++
		userRepo.getByIDUser.Balance += amount
		return nil
	}
	f.service = &PaymentService{
		entClient:       f.client,
		loadBalancer:    newWebhookProviderTestLoadBalancer(f.client),
		registry:        payment.NewRegistry(),
		providersLoaded: true,
		userRepo:        userRepo,
		redeemService:   NewRedeemService(f.redeemRepo, userRepo, nil, nil, nil, f.client, nil, nil),
	}
	return f
}

func (f *easyPayAmountFixture) notify(t *testing.T, money string) error {
	t.Helper()
	prov, err := f.service.GetWebhookProvider(f.ctx, payment.TypeEasyPay, f.order.OutTradeNo)
	if err != nil {
		return err
	}
	values := url.Values{
		"pid":          {f.config["pid"]},
		"type":         {payment.TypeAlipay},
		"out_trade_no": {f.order.OutTradeNo},
		"trade_no":     {"EXAMPLE-TAIL-TRADE"},
		"money":        {money},
		"trade_status": {"TRADE_SUCCESS"},
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+values.Get(key))
	}
	signature := md5.Sum([]byte(strings.Join(parts, "&") + f.config["pkey"]))
	values.Set("sign", hex.EncodeToString(signature[:]))
	values.Set("sign_type", "MD5")
	notification, err := prov.VerifyNotification(f.ctx, values.Encode(), nil)
	if err != nil {
		return err
	}
	if err := f.service.ConfirmNotificationUpstream(f.ctx, prov, notification); err != nil {
		return err
	}
	return f.service.HandlePaymentNotification(f.ctx, notification, prov.ProviderKey())
}

func (f *easyPayAmountFixture) requireState(t *testing.T, status string, payAmount, balance float64, creditCount int) {
	t.Helper()
	order, err := f.client.PaymentOrder.Get(f.ctx, f.order.ID)
	require.NoError(t, err)
	require.Equal(t, status, order.Status)
	require.Equal(t, f.order.Amount, order.Amount, "tail adjustment must not change credited order value")
	require.Equal(t, payAmount, order.PayAmount)
	user, err := f.client.User.Get(f.ctx, f.order.UserID)
	require.NoError(t, err)
	require.Equal(t, balance, user.Balance)
	require.Equal(t, creditCount, f.balanceUpdates)
	require.Len(t, f.redeemRepo.useCalls, creditCount)
	for _, action := range []string{"ORDER_PAID", "RECHARGE_SUCCESS"} {
		count, err := f.client.PaymentAuditLog.Query().Where(
			paymentauditlog.OrderIDEQ(strconv.FormatInt(f.order.ID, 10)),
			paymentauditlog.ActionEQ(action),
		).Count(f.ctx)
		require.NoError(t, err)
		require.Equal(t, creditCount, count, action)
	}
}

func TestEasyPayAmountAdjustmentFulfillsNotificationAndQueryOnce(t *testing.T) {
	for _, expected := range []float64{10, 20} {
		for _, cents := range []int{1, 2, 3} {
			for _, path := range []string{"notification", "query"} {
				t.Run(fmt.Sprintf("amount_%.0f_adjustment_%02d_%s", expected, cents, path), func(t *testing.T) {
					f := newEasyPayAmountFixture(t, expected, "0.03")
					paid := float64(int(expected)*100+cents) / 100
					f.queryAmount.Store(fmt.Sprintf("%.2f", paid))
					if path == "notification" {
						require.NoError(t, f.notify(t, fmt.Sprintf("%.2f", expected)))
					} else {
						order, err := f.service.VerifyOrderByOutTradeNo(f.ctx, f.order.OutTradeNo, f.order.UserID)
						require.NoError(t, err)
						require.Equal(t, OrderStatusCompleted, order.Status)
					}
					f.requireState(t, OrderStatusCompleted, paid, expected, 1)
					require.NoError(t, f.notify(t, fmt.Sprintf("%.2f", expected)))
					require.NoError(t, f.notify(t, fmt.Sprintf("%.2f", paid)))
					_, err := f.service.VerifyOrderByOutTradeNo(f.ctx, f.order.OutTradeNo, f.order.UserID)
					require.NoError(t, err)
					f.requireState(t, OrderStatusCompleted, paid, expected, 1)
					require.Positive(t, f.queryCalls.Load())
				})
			}
		}
	}
}

func TestEasyPayAmountAdjustmentRejectsUnconfiguredAndOutOfRangePayments(t *testing.T) {
	for _, tc := range []struct {
		name, maxAdjustment, queried string
	}{
		{name: "not configured", queried: "10.02"},
		{name: "explicitly disabled", maxAdjustment: "0", queried: "10.02"},
		{name: "exceeds maximum", maxAdjustment: "0.03", queried: "10.04"},
		{name: "underpaid one cent", maxAdjustment: "0.03", queried: "9.99"},
		{name: "underpaid two cents", maxAdjustment: "0.03", queried: "9.98"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEasyPayAmountFixture(t, 10, tc.maxAdjustment)
			f.queryAmount.Store(tc.queried)
			require.Error(t, f.notify(t, "10.00"))
			require.Error(t, f.notify(t, tc.queried), "matching notify/query must still satisfy the order-bound amount policy")
			order, err := f.service.VerifyOrderByOutTradeNo(f.ctx, f.order.OutTradeNo, f.order.UserID)
			require.NoError(t, err)
			require.Equal(t, OrderStatusPending, order.Status)
			f.requireState(t, OrderStatusPending, 10, 0, 0)
		})
	}
}

func TestEasyPayAmountAdjustmentCannotUseAnotherInstancesAllowance(t *testing.T) {
	f := newEasyPayAmountFixture(t, 10, "")
	otherConfig := make(map[string]string, len(f.config)+1)
	for key, value := range f.config {
		otherConfig[key] = value
	}
	otherConfig["pid"] = "EXAMPLE-OTHER-MERCHANT"
	otherConfig["pkey"] = "example-other-payment-key"
	otherConfig["maxAmountAdjustment"] = "0.99"
	_, err := f.client.PaymentProviderInstance.Create().
		SetProviderKey(payment.TypeEasyPay).
		SetName("Example unrelated permissive instance").
		SetConfig(encryptWebhookProviderConfig(t, otherConfig)).
		SetSupportedTypes(payment.TypeAlipay).
		SetEnabled(true).
		Save(f.ctx)
	require.NoError(t, err)
	f.queryAmount.Store("10.02")
	require.Error(t, f.notify(t, "10.02"))
	order, err := f.service.VerifyOrderByOutTradeNo(f.ctx, f.order.OutTradeNo, f.order.UserID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, order.Status)
	f.requireState(t, OrderStatusPending, 10, 0, 0)
}

func TestEasyPayAmountAdjustmentRejectsChangedSettledPaymentAndStaleSnapshot(t *testing.T) {
	f := newEasyPayAmountFixture(t, 10, "0.03")
	f.queryAmount.Store("10.03")
	require.NoError(t, f.notify(t, "10.00"))
	f.requireState(t, OrderStatusCompleted, 10.03, 10, 1)
	for _, changed := range []string{"10.02", "10.06"} {
		f.queryAmount.Store(changed)
		require.Error(t, f.notify(t, changed), "a settled order must match its recorded payment exactly")
		f.requireState(t, OrderStatusCompleted, 10.03, 10, 1)
	}
	// A stale pending snapshot can lose the first-payment CAS after validation.
	require.Error(t, f.service.toPaid(f.ctx, f.order, "EXAMPLE-TAIL-TRADE", 10.02, payment.TypeEasyPay))
	require.Error(t, f.service.toPaid(f.ctx, f.order, "EXAMPLE-DIFFERENT-TRADE", 10.03, payment.TypeEasyPay))
	require.NoError(t, f.service.toPaid(f.ctx, f.order, "EXAMPLE-TAIL-TRADE", 10.03, payment.TypeEasyPay))
	f.requireState(t, OrderStatusCompleted, 10.03, 10, 1)
}

func TestEasyPayAmountAdjustmentQueryDoesNotHideTradeNumberCaseChanges(t *testing.T) {
	f := newEasyPayAmountFixture(t, 10, "0.03")
	f.queryAmount.Store("10.02")
	order, err := f.client.PaymentOrder.UpdateOneID(f.order.ID).
		SetPaymentTradeNo("example-tail-trade").Save(f.ctx)
	require.NoError(t, err)

	// The query reports the same letters with a different case. The actual
	// identifier must reach validation instead of retaining the stored value.
	verified, err := f.service.VerifyOrderByOutTradeNo(f.ctx, order.OutTradeNo, order.UserID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, verified.Status)
	f.requireState(t, OrderStatusPending, 10, 0, 0)
	reloaded, err := f.client.PaymentOrder.Get(f.ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, "example-tail-trade", reloaded.PaymentTradeNo)
	count, err := f.client.PaymentAuditLog.Query().Where(
		paymentauditlog.OrderIDEQ(strconv.FormatInt(order.ID, 10)),
		paymentauditlog.ActionEQ("PAYMENT_AMOUNT_MISMATCH"),
	).Count(f.ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	// An exact upstream match can subsequently complete the pending order.
	f.queryTradeNo.Store("example-tail-trade")
	verified, err = f.service.VerifyOrderByOutTradeNo(f.ctx, order.OutTradeNo, order.UserID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCompleted, verified.Status)
	f.requireState(t, OrderStatusCompleted, 10.02, 10, 1)
}

func TestEasyPayAmountAdjustmentQueryRecordsTradeNumberEqualToOrderReference(t *testing.T) {
	f := newEasyPayAmountFixture(t, 10, "0.03")
	f.queryAmount.Store("10.02")
	f.queryTradeNo.Store(f.order.OutTradeNo)
	verified, err := f.service.VerifyOrderByOutTradeNo(f.ctx, f.order.OutTradeNo, f.order.UserID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCompleted, verified.Status)
	require.Equal(t, f.order.OutTradeNo, verified.PaymentTradeNo)
	f.requireState(t, OrderStatusCompleted, 10.02, 10, 1)

	// Querying a completed order with a changed actual trade number must
	// record a mismatch even though the original trade equals out_trade_no.
	f.queryTradeNo.Store("EXAMPLE-DIFFERENT-TRADE")
	f.service.reconcilePaid(f.ctx, verified)
	count, err := f.client.PaymentAuditLog.Query().Where(
		paymentauditlog.OrderIDEQ(strconv.FormatInt(f.order.ID, 10)),
		paymentauditlog.ActionEQ("PAYMENT_AMOUNT_MISMATCH"),
	).Count(f.ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.ErrorContains(t,
		f.service.toPaid(f.ctx, f.order, "EXAMPLE-DIFFERENT-TRADE", 10.02, payment.TypeEasyPay),
		"trade_no mismatch",
	)
	f.requireState(t, OrderStatusCompleted, 10.02, 10, 1)
	reloaded, err := f.client.PaymentOrder.Get(f.ctx, f.order.ID)
	require.NoError(t, err)
	require.Equal(t, f.order.OutTradeNo, reloaded.PaymentTradeNo)
}
