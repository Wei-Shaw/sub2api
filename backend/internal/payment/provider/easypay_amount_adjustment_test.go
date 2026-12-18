package provider

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
)

func TestEasyPayValidateOrderAmount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, max, currency string
		expected, paid      float64
		wantOK              bool
	}{
		{"default ten one cent", "", "CNY", 10, 10.01, true},
		{"default twenty one cent", "", "CNY", 20, 20.01, true},
		{"default refuses two cents", "", "CNY", 10, 10.02, false},
		{"configured exact", "0.03", "CNY", 10, 10, true},
		{"configured one cent", "0.03", "CNY", 10, 10.01, true},
		{"configured two cents", "0.03", "CNY", 10, 10.02, true},
		{"configured twenty one cent", "0.03", "CNY", 20, 20.01, true},
		{"configured twenty two cents", "0.03", "CNY", 20, 20.02, true},
		{"configured upper bound ten", "0.03", "CNY", 10, 10.03, true},
		{"configured upper bound twenty", "0.03", "CNY", 20, 20.03, true},
		{"configured maximum", "0.99", "CNY", 20, 20.99, true},
		{"configured exceeds maximum", "0.99", "CNY", 20, 21, false},
		{"configured over upper bound", "0.03", "CNY", 10, 10.04, false},
		{"configured underpaid", "0.03", "CNY", 10, 9.99, false},
		{"configured fractional cent", "0.03", "CNY", 10, 10.001, false},
		{"configured fractional original", "0.03", "CNY", 10.001, 10.01, false},
		{"configured currency mismatch", "0.03", "USD", 10, 10.02, false},
		{"invalid config", "NaN", "CNY", 10, 10.02, false},
		{"nonfinite expected", "0.03", "CNY", math.NaN(), 10, false},
		{"nonfinite paid", "0.03", "CNY", 10, math.Inf(1), false},
		{"zero paid", "0.03", "CNY", 10, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := &EasyPay{config: map[string]string{"maxAmountAdjustment": tc.max}}
			err := gateway.ValidateOrderAmount(tc.expected, tc.paid, tc.currency)
			if (err == nil) != tc.wantOK {
				t.Fatalf("ValidateOrderAmount(%v, %v, %q), max=%q: %v", tc.expected, tc.paid, tc.currency, tc.max, err)
			}
		})
	}
}

func TestEasyPayConfirmNotificationAmountAdjustment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, max, queried, tradeNo, orderID string
		notified                             float64
		status                               int
		wantOK                               bool
	}{
		{name: "disabled refuses one cent", queried: "10.01", notified: 10},
		{name: "disabled refuses two cents", queried: "10.02", notified: 10},
		{name: "enabled one cent", max: "0.03", queried: "10.01", notified: 10, wantOK: true},
		{name: "enabled two cents", max: "0.03", queried: "10.02", notified: 10, wantOK: true},
		{name: "enabled upper bound", max: "0.03", queried: "10.03", notified: 10, wantOK: true},
		{name: "enabled twenty boundary", max: "0.03", queried: "20.03", notified: 20, wantOK: true},
		{name: "already adjusted notification", max: "0.03", queried: "10.02", notified: 10.02, wantOK: true},
		{name: "maximum allowed", max: "0.99", queried: "10.99", notified: 10, wantOK: true},
		{name: "exceeds upper bound", max: "0.03", queried: "10.04", notified: 10},
		{name: "underpaid", max: "0.03", queried: "9.99", notified: 10},
		{name: "fractional cent", max: "0.03", queried: "10.001", notified: 10},
		{name: "fraction below float precision", max: "0.03", queried: "10.000000000000000001", notified: 10},
		{name: "foreign trade", max: "0.03", queried: "10.02", notified: 10, tradeNo: "foreign-trade"},
		{name: "foreign order", max: "0.03", queried: "10.02", notified: 10, orderID: "foreign-order"},
		{name: "unpaid", max: "0.03", queried: "10.02", notified: 10, status: -1},
		{name: "NaN query", max: "0.03", queried: "NaN", notified: 10},
		{name: "infinite query", max: "0.03", queried: "+Inf", notified: 10},
		{name: "NaN notification", max: "0.03", queried: "10", notified: math.NaN()},
		{name: "infinite notification", max: "0.03", queried: "10", notified: math.Inf(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tradeNo := tc.tradeNo
			if tradeNo == "" {
				tradeNo = "2026101600001"
			}
			orderID := tc.orderID
			if orderID == "" {
				orderID = "sub2_ORDER1"
			}
			status := 1
			if tc.status < 0 {
				status = 0
			}
			body := fmt.Sprintf(`{"code":1,"money":%q,"trade_no":%q,"out_trade_no":%q,"status":%d}`, tc.queried, tradeNo, orderID, status)
			gateway, calls := newConfirmTestEasyPay(t, body, http.StatusOK)
			gateway.config["maxAmountAdjustment"] = tc.max
			n := confirmTestNotification()
			n.Amount = tc.notified
			err := gateway.ConfirmNotification(context.Background(), n)
			if (err == nil) != tc.wantOK {
				t.Fatalf("ConfirmNotification: err=%v; want success=%t", err, tc.wantOK)
			}
			if calls.Load() != 1 {
				t.Fatalf("queries=%d; want 1", calls.Load())
			}
			if tc.wantOK {
				want, _ := strconv.ParseFloat(tc.queried, 64)
				if n.Amount != want {
					t.Fatalf("normalized amount=%v; want %v", n.Amount, want)
				}
			} else if n.Amount != tc.notified && !(math.IsNaN(n.Amount) && math.IsNaN(tc.notified)) {
				t.Fatalf("failed confirmation changed amount from %v to %v", tc.notified, n.Amount)
			}
		})
	}
}

func TestEasyPayAdjustmentQueryRequiresOrderAndTradeIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		wantOK     bool
	}{
		{"matching identifiers", `{"code":1,"out_trade_no":"sub2_ORDER1","trade_no":"TRADE1","money":"10.02","status":1}`, true},
		{"missing order", `{"code":1,"trade_no":"TRADE1","money":"10.02","status":1}`, false},
		{"missing trade", `{"code":1,"out_trade_no":"sub2_ORDER1","money":"10.02","status":1}`, false},
		{"empty identifiers", `{"code":1,"out_trade_no":"","trade_no":"","money":"10.02","status":1}`, false},
		{"foreign order", `{"code":1,"out_trade_no":"OTHER_ORDER","trade_no":"TRADE1","money":"10.02","status":1}`, false},
		{"nonfinite amount", `{"code":1,"out_trade_no":"sub2_ORDER1","trade_no":"TRADE1","money":"NaN","status":1}`, false},
		{"subcent amount", `{"code":1,"out_trade_no":"sub2_ORDER1","trade_no":"TRADE1","money":"10.000000000000000001","status":1}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			gateway := newTestEasyPay(t, server.URL)
			gateway.config["maxAmountAdjustment"] = "0.03"
			_, err := gateway.QueryOrder(context.Background(), "sub2_ORDER1")
			if (err == nil) != tc.wantOK {
				t.Fatalf("QueryOrder error=%v; want success=%t", err, tc.wantOK)
			}
			n := confirmTestNotification()
			n.TradeNo = "TRADE1"
			err = gateway.ConfirmNotification(context.Background(), n)
			if (err == nil) != tc.wantOK {
				t.Fatalf("ConfirmNotification error=%v; want success=%t", err, tc.wantOK)
			}
		})
	}
}

func TestEasyPayQueryPreservesActualTradeIdentity(t *testing.T) {
	t.Parallel()
	for _, tradeNo := range []string{"sub2_ORDER1", "example-TRADE", "example-trade", ""} {
		t.Run(tradeNo, func(t *testing.T) {
			body := fmt.Sprintf(`{"code":1,"out_trade_no":"sub2_ORDER1","trade_no":%q,"money":"10.00","status":1}`, tradeNo)
			gateway, _ := newConfirmTestEasyPay(t, body, http.StatusOK)
			response, err := gateway.QueryOrder(context.Background(), "sub2_ORDER1")
			if err != nil {
				t.Fatal(err)
			}
			if response.Metadata["trade_no"] != tradeNo {
				t.Fatalf("actual trade number=%q; want %q", response.Metadata["trade_no"], tradeNo)
			}
			if tradeNo == "" {
				if _, exists := response.Metadata["trade_no"]; exists {
					t.Fatal("fallback query reference must not become an actual trade identity")
				}
				if response.TradeNo != "sub2_ORDER1" {
					t.Fatalf("legacy fallback=%q; want query reference", response.TradeNo)
				}
			} else if response.TradeNo != tradeNo {
				t.Fatalf("response trade number=%q; want %q", response.TradeNo, tradeNo)
			}
		})
	}
}

func TestNewEasyPayRejectsInvalidAmountAdjustment(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"-0.01", "1.00", "0.001", "NaN", "Inf"} {
		config := map[string]string{
			"pid": "1001", "pkey": "test-key", "apiBase": "https://example.invalid",
			"notifyUrl": "https://example.invalid/notify", "returnUrl": "https://example.invalid/return",
			"maxAmountAdjustment": value,
		}
		if _, err := NewEasyPay("test", config); err == nil {
			t.Errorf("NewEasyPay accepted invalid adjustment %q", value)
		}
	}
}

func TestEasyPayAdjustmentRejectsSignedSubcentAndNonfiniteAmounts(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"10.001", "10.000000000000000001", "NaN", "+Inf", "0", "-10"} {
		t.Run(value, func(t *testing.T) {
			gateway := easyPayPoCProvider()
			gateway.config["maxAmountAdjustment"] = "0.03"
			params := map[string]string{
				"pid": gateway.config["pid"], "type": "alipay", "out_trade_no": "sub2_ORDER1",
				"trade_no": "TRADE1", "money": value, "trade_status": "TRADE_SUCCESS",
			}
			params["sign"] = easyPaySign(params, gateway.config["pkey"])
			params["sign_type"] = "MD5"
			form := url.Values{}
			for k, v := range params {
				form.Set(k, v)
			}
			if _, err := gateway.VerifyNotification(context.Background(), form.Encode(), nil); err == nil {
				t.Fatalf("VerifyNotification accepted invalid signed amount %q", value)
			}
		})
	}
}
