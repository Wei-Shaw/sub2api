package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func TestXunhuPayCheckoutAndNotification(t *testing.T) {
	const orderID, tradeNo = "sub2_20261209AbCdEx12", "HPJ123"
	p, err := NewXunhuPay("1", map[string]string{
		"appId": "merchant-1", "appSecret": "test-secret", "balanceMultiplier": "0.14",
		"notifyUrl": "https://merchant.example/api/v1/payment/webhook/xunhupay",
		"returnUrl": "https://merchant.example/payment/result",
		"apiBase":   "https://gateway.merchant.example/subsite/payment/do.html",
	})
	require.NoError(t, err)
	require.Equal(t, "https://gateway.merchant.example/subsite", p.gateway)
	amounts := make(chan string, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var fields map[string]string
		if err := json.NewDecoder(r.Body).Decode(&fields); err != nil ||
			r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json; charset=UTF-8" ||
			fields["appid"] != p.appID || fields["hash"] != xunhuSign(fields, p.secret) ||
			len(fields["nonce_str"]) != 32 || fields["time"] == "" {
			t.Error("invalid signed gateway request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/payment/do.html":
			if fields["version"] != "1.1" || fields["trade_order_id"] != orderID ||
				fields["total_fee"] != "16.21" || fields["notify_url"] != p.notifyURL ||
				fields["return_url"] != p.returnURL+"?order_id=1" || fields["title"] != "Test ＆ title" {
				t.Errorf("unexpected checkout fields: %v", fields)
			}
			_, _ = io.WriteString(w, `{"errcode":0,"openid":"123456","url_qrcode":"https://pay.example/qr.png","url":"https://pay.example/cashier"}`)
		case "/payment/query.html":
			if fields["out_trade_order"] != orderID {
				t.Errorf("unexpected query order: %s", fields["out_trade_order"])
			}
			reply := <-amounts
			_, _ = io.WriteString(w, reply)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	p.client = server.Client()
	p.gateway = server.URL

	ctx := context.Background()
	req := payment.CreatePaymentRequest{
		OrderID: orderID, Amount: "16.21", ReturnURL: p.returnURL + "?order_id=1", Subject: "Test & title",
	}
	created, err := p.CreatePayment(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "https://pay.example/qr.png", created.QRCode)
	require.Empty(t, created.PayURL)
	require.Empty(t, created.TradeNo, "the legacy openid is not the callback's open_order_id")

	req.IsMobile = true
	created, err = p.CreatePayment(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "https://pay.example/cashier", created.PayURL)
	require.Empty(t, created.QRCode)
	require.Equal(t, "CNY", created.Currency)

	fields := map[string]string{
		"appid": p.appID, "trade_order_id": orderID, "open_order_id": tradeNo,
		"status": "OD", "total_fee": "16.21", "time": "1796760000",
	}
	form := url.Values{}
	for key, value := range fields {
		form.Set(key, value)
	}
	form.Set("hash", xunhuSign(fields, p.secret))
	body := form.Encode()

	notification, err := p.VerifyNotification(ctx, body, nil)
	require.NoError(t, err)
	require.Equal(t, orderID, notification.OrderID)
	require.Equal(t, tradeNo, notification.TradeNo)
	require.Equal(t, 16.21, notification.Amount)
	require.Equal(t, "CNY", notification.Metadata["currency"])
	fields["status"] = "CD"
	form.Set("status", "CD")
	form.Set("hash", xunhuSign(fields, p.secret))
	refunded, err := p.VerifyNotification(ctx, form.Encode(), nil)
	require.NoError(t, err)
	require.Equal(t, payment.NotificationStatusRefunded, refunded.Status)

	for _, invalid := range []string{strings.Replace(body, "16.21", "16.22", 1), body + "&total_fee=1"} {
		_, err := p.VerifyNotification(ctx, invalid, nil)
		require.Error(t, err)
	}

	amounts <- `{"errcode":"0","data":{"open_order_id":"HPJ123","status":"OD"}}`
	require.NoError(t, p.ConfirmNotification(ctx, notification))

	amounts <- `{"errcode":0,"open_order_id":"HPJ123","status":"OD","total_fee":16.21}`
	paid, err := p.QueryOrder(ctx, orderID)
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusPaid, paid.Status)
	require.Equal(t, 16.21, paid.Amount)

	amounts <- `{"errcode":0,"data":{"open_order_id":"wrong","status":"OD","total_fee":"16.21"}}`
	require.ErrorContains(t, p.ConfirmNotification(ctx, notification), "did not confirm")

	amounts <- `{"errcode":0,"data":{"open_order_id":"HPJ123","status":"OD","total_fee":"16.22"}}`
	require.ErrorContains(t, p.ConfirmNotification(ctx, notification), "amount does not match")

	amounts <- `{"errcode":0,"data":{"open_order_id":"HPJ123","status":"OD"}}`
	_, err = p.QueryOrder(ctx, orderID)
	require.ErrorContains(t, err, "lacks a valid amount")
}

func TestXunhuPayGatewayRejectsPrivateDialTargets(t *testing.T) {
	for _, address := range []string{"127.0.0.1:443", "10.0.0.2:443", "[::ffff:192.168.0.1]:443", "[fe80::1%lo0]:443"} {
		require.Error(t, xunhuCheckDialAddress("tcp", address, nil))
	}
	require.NoError(t, xunhuCheckDialAddress("tcp", "8.8.8.8:443", nil))
}
