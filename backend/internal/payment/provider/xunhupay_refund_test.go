package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func TestXunhuRefundProtocol(t *testing.T) {
	const orderID = "sub2_20261209Refund01"
	requests := atomic.Int32{}
	response := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["hash"] != xunhuSign(payload, "test-secret") {
			t.Error("expected a signed JSON request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/payment/refund.html":
			if payload["trade_order_id"] != orderID || payload["reason"] != "customer request" || payload["amount"] != "" || payload["refund_fee"] != "" {
				t.Errorf("unexpected XunhuPay refund payload: %v", payload)
			}
		case "/payment/query.html":
			if payload["out_trade_order"] != orderID {
				t.Errorf("unexpected XunhuPay refund query payload: %v", payload)
			}
		default:
			t.Errorf("unexpected XunhuPay path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, <-response)
	}))
	defer server.Close()
	p := &XunhuPay{appID: "merchant-1", secret: "test-secret", gateway: server.URL, client: server.Client()}
	ctx := context.Background()
	req := payment.RefundRequest{OrderID: orderID, TradeNo: "HPJ123", Amount: "50", OriginalAmount: "100", Reason: "customer request"}

	_, err := p.Refund(ctx, req)
	require.ErrorContains(t, err, "full refund")
	require.Zero(t, requests.Load())

	req.Amount = "100"
	for _, tc := range []struct {
		name, body, want string
		wantError        bool
	}{
		{"refunded", `{"errcode":0,"trade_order_id":"sub2_20261209Refund01","refund_status":"CD","refund_fee":100,"out_refund_no":"rf_1"}`, payment.ProviderStatusRefunded, false},
		{"processing", `{"errcode":0,"trade_order_id":"sub2_20261209Refund01","refund_status":"RD","out_refund_no":"rf_1"}`, payment.ProviderStatusPending, false},
		{"wrong amount", `{"errcode":0,"trade_order_id":"sub2_20261209Refund01","refund_status":"CD","refund_fee":50}`, payment.ProviderStatusPending, true},
		{"wrong order", `{"errcode":0,"trade_order_id":"another_order","refund_status":"CD","refund_fee":100}`, payment.ProviderStatusPending, true},
		{"undecodable", `invalid JSON`, payment.ProviderStatusPending, true},
		{"refund failed", `{"errcode":0,"trade_order_id":"sub2_20261209Refund01","refund_status":"UD"}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response <- tc.body
			refund, err := p.Refund(ctx, req)
			if tc.wantError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			if tc.want == "" {
				require.Nil(t, refund)
			} else {
				require.Equal(t, tc.want, refund.Status)
			}
		})
	}

	query := payment.RefundQueryRequest{OrderID: req.OrderID, TradeNo: req.TradeNo, RefundID: "rf_1", Amount: "100"}
	for _, tc := range []struct{ body, want string }{
		{`{"errcode":0,"data":{"open_order_id":"HPJ123","status":"CD"}}`, payment.ProviderStatusPending},
		{`{"errcode":0,"data":{"open_order_id":"HPJ123","refund_status":"CD","refund_fee":100,"out_refund_no":"rf_1"}}`, payment.ProviderStatusRefunded},
		{`{"errcode":0,"data":{"open_order_id":"HPJ123","refund_status":"UD","out_refund_no":"old"}}`, payment.ProviderStatusPending},
		{`{"errcode":0,"data":{"open_order_id":"HPJ123","refund_status":"UD","out_refund_no":"rf_1"}}`, payment.ProviderStatusFailed},
	} {
		response <- tc.body
		refund, err := p.QueryRefund(ctx, query)
		require.NoError(t, err)
		require.Equal(t, tc.want, refund.Status)
	}
}
