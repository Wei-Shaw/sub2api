//go:build unit

package provider

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/wechatpay-apiv3/wechatpay-go/core"
	"github.com/wechatpay-apiv3/wechatpay-go/services/payments"
	"github.com/wechatpay-apiv3/wechatpay-go/services/payments/native"
	"github.com/wechatpay-apiv3/wechatpay-go/services/refunddomestic"
)

func TestWxpayRemainderRefundReportsUncreatedRefundsAsFailed(t *testing.T) {
	origQuery, origCreate := wxpayQueryOrderByOutTradeNo, wxpayRefundCreate
	t.Cleanup(func() { wxpayQueryOrderByOutTradeNo, wxpayRefundCreate = origQuery, origCreate })

	total := int64(8000)
	okQuery := func(context.Context, native.NativeApiService, native.QueryOrderByOutTradeNoRequest) (*payments.Transaction, *core.APIResult, error) {
		return &payments.Transaction{Amount: &payments.TransactionAmount{Total: &total}}, nil, nil
	}
	cases := []struct {
		name      string
		requestID string
		queryErr  error
		createErr error
		wantResp  bool
		want      string
		creates   int
	}{
		{name: "order query fails before refund", requestID: "rabc", queryErr: errors.New("timeout"), wantResp: true, want: payment.ProviderStatusFailed},
		{name: "wechat rejects refund", requestID: "rabc", createErr: &core.APIError{StatusCode: 403, Code: "NOT_ENOUGH"}, wantResp: true, want: payment.ProviderStatusFailed, creates: 1},
		{name: "wechat system error", requestID: "rabc", createErr: &core.APIError{StatusCode: 500, Code: "SYSTEM_ERROR"}, wantResp: true, want: payment.ProviderStatusPending, creates: 1},
		{name: "transport error", requestID: "rabc", createErr: errors.New("connection reset"), wantResp: true, want: payment.ProviderStatusPending, creates: 1},
		{name: "first refund keeps legacy error", queryErr: errors.New("timeout")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			creates := 0
			wxpayQueryOrderByOutTradeNo = okQuery
			if tc.queryErr != nil {
				wxpayQueryOrderByOutTradeNo = func(context.Context, native.NativeApiService, native.QueryOrderByOutTradeNoRequest) (*payments.Transaction, *core.APIResult, error) {
					return nil, nil, tc.queryErr
				}
			}
			wxpayRefundCreate = func(_ context.Context, _ refunddomestic.RefundsApiService, req refunddomestic.CreateRequest) (*refunddomestic.Refund, *core.APIResult, error) {
				creates++
				if got := *req.OutRefundNo; got != "sub2_1-refund-rabc" {
					t.Fatalf("out_refund_no = %q", got)
				}
				if *req.Amount.Refund != 1600 || *req.Amount.Total != total {
					t.Fatalf("amount = %d/%d", *req.Amount.Refund, *req.Amount.Total)
				}
				return nil, nil, tc.createErr
			}
			w := &Wxpay{config: map[string]string{"mchId": "mch"}, coreClient: &core.Client{}}
			resp, err := w.Refund(context.Background(), payment.RefundRequest{OrderID: "sub2_1", Amount: "16.00", RequestID: tc.requestID})
			if err == nil {
				t.Fatal("expected error")
			}
			if creates != tc.creates {
				t.Fatalf("create calls = %d, want %d", creates, tc.creates)
			}
			if !tc.wantResp {
				if resp != nil {
					t.Fatalf("resp = %+v, want nil", resp)
				}
				return
			}
			if resp == nil || resp.Status != tc.want || resp.RefundID != "sub2_1-refund-rabc" {
				t.Fatalf("resp = %+v, want status %s", resp, tc.want)
			}
		})
	}
}
