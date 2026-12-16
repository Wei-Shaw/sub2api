package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
)

// liveQueryBodyOrder296 is the verbatim /payment/query.html response captured
// from the provider on 2026-12-09 for order 296: the user had paid 10.00 CNY at
// 11:01:02, but the platform read the amount as 0 and never credited the balance.
// The query endpoint reports the amount in "total_amount"; only the async
// notification payload uses "total_fee".
const liveQueryBodyOrder296 = `{"errcode":0,"errmsg":"","data":{"open_order_id":"20311213936","total_amount":"10.00","title":"辰数AI 10.00 CNY","status":"OD","plugins":"","payment_method":"sub-wechat","transaction_id":"4500000638202612096312832595","paid_date":"2026-12-09 11:01:02","pay_url":"{}","out_trade_order":"sub2_20261209GuW1o7rH"}}`

func newHupijiaoQueryTestProvider(t *testing.T, body string) *Hupijiao {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %q, want %q", r.Method, http.MethodPost)
		}
		if r.URL.Path != "/payment/query.html" {
			t.Errorf("path = %q, want /payment/query.html", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)

	prov, err := NewHupijiao("1", map[string]string{
		"appid": "app-123", "appsecret": "secret", "apiBase": server.URL,
		"notifyUrl": "https://merchant.example/api/v1/payment/webhook/hupijiao",
		"returnUrl": "https://merchant.example/payment/result",
	})
	if err != nil {
		t.Fatalf("NewHupijiao: %v", err)
	}
	return prov
}

// TestHupijiaoQueryOrderReadsPaidAmountFromLiveResponse is the regression test for
// the 2026-12-09 lost top-up: a paid order must report its real amount.
func TestHupijiaoQueryOrderReadsPaidAmountFromLiveResponse(t *testing.T) {
	prov := newHupijiaoQueryTestProvider(t, liveQueryBodyOrder296)

	resp, err := prov.QueryOrder(context.Background(), "sub2_20261209GuW1o7rH")
	if err != nil {
		t.Fatalf("QueryOrder returned error: %v", err)
	}
	if resp.Status != payment.ProviderStatusPaid {
		t.Fatalf("status = %q, want %q", resp.Status, payment.ProviderStatusPaid)
	}
	if resp.Amount != 10 {
		t.Fatalf("amount = %v, want 10 (a paid order must never be read as 0)", resp.Amount)
	}
	if resp.TradeNo != "20311213936" {
		t.Fatalf("trade_no = %q, want the provider open_order_id", resp.TradeNo)
	}
}

// TestHupijiaoQueryOrderAmountlessPendingOrderStillReportsZero locks the remaining
// legitimate zero: an order that was never paid carries no amount.
func TestHupijiaoQueryOrderAmountlessPendingOrderStillReportsZero(t *testing.T) {
	body := `{"errcode":0,"data":{"status":"WP","open_order_id":"hp-2"}}`
	prov := newHupijiaoQueryTestProvider(t, body)

	resp, err := prov.QueryOrder(context.Background(), "sub2-order-2")
	if err != nil {
		t.Fatalf("QueryOrder returned error: %v", err)
	}
	if resp.Status != payment.ProviderStatusPending {
		t.Fatalf("status = %q, want %q", resp.Status, payment.ProviderStatusPending)
	}
	if resp.Amount != 0 {
		t.Fatalf("amount = %v, want 0 for an unpaid order without an amount", resp.Amount)
	}
}
