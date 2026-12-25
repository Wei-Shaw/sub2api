package provider

import (
	"context"
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/smartwalle/alipay/v3"
)

// AIPayRefundID is stable across retries, including after a lost HTTP response.
func AIPayRefundID(orderID, amount string) string {
	return orderID + alipayRefundRequestSep + alipayRefundRequestNoSuffix(amount)
}

func sameRefundAmount(actual, expected string) bool {
	a, e1 := aiPayAmount(actual)
	b, e2 := aiPayAmount(expected)
	return e1 == nil && e2 == nil && a == b
}

// Refund never reports an uncertain outcome as a definitive rejection. The
// persisted request number is used for read-only reconciliation in that case.
func (a *AIPay) Refund(ctx context.Context, req payment.RefundRequest) (*payment.RefundResponse, error) {
	amt, err := aiPayAmount(req.Amount)
	if err != nil || req.Amount != payment.FormatAmountForCurrency(amt, "CNY") || req.OrderID == "" || req.TradeNo == "" || req.TradeNo == req.OrderID {
		return nil, fmt.Errorf("invalid aipay refund identifiers or amount")
	}
	client, err := a.getClient()
	if err != nil {
		return nil, fmt.Errorf("aipay refund client unavailable")
	}
	id := AIPayRefundID(req.OrderID, req.Amount)
	resp := &payment.RefundResponse{RefundID: id, Status: payment.ProviderStatusPending}
	r, err := alipayTradeRefund(ctx, client, alipay.TradeRefund{OutTradeNo: req.OrderID, RefundAmount: req.Amount, RefundReason: req.Reason, OutRequestNo: id})
	if err != nil || r == nil {
		return resp, fmt.Errorf("aipay refund outcome unknown")
	}
	if r.Code != alipay.CodeSuccess {
		// Only a signed, definitive business rejection can release a held deduction.
		switch r.SubCode {
		case "ACQ.REASON_TRADE_REFUND_FEE_ERR", "ACQ.REFUND_AMT_NOT_EQUAL_TOTAL", "ACQ.TRADE_NOT_EXIST", "ACQ.TRADE_STATUS_ERROR", "ACQ.REFUND_AMOUNT_EXCEED":
			resp.Status = payment.ProviderStatusFailed
			return resp, nil
		default:
			return resp, fmt.Errorf("aipay refund requires reconciliation")
		}
	}
	if r.OutTradeNo != req.OrderID || r.TradeNo != req.TradeNo || !sameRefundAmount(r.RefundFee, req.Amount) {
		return resp, fmt.Errorf("aipay refund response mismatch")
	}
	if r.FundChange == alipayFundChangeYes {
		resp.Status = payment.ProviderStatusSuccess
	}
	return resp, nil
}

func (a *AIPay) QueryRefund(ctx context.Context, req payment.RefundQueryRequest) (*payment.RefundResponse, error) {
	if _, err := aiPayAmount(req.Amount); err != nil || req.OrderID == "" || req.TradeNo == "" || req.RefundID != AIPayRefundID(req.OrderID, req.Amount) {
		return nil, fmt.Errorf("invalid aipay refund query")
	}
	client, err := a.getClient()
	if err != nil {
		return nil, fmt.Errorf("aipay refund query client unavailable")
	}
	r, err := alipayTradeFastPayRefundQuery(ctx, client, alipay.TradeFastPayRefundQuery{OutTradeNo: req.OrderID, OutRequestNo: req.RefundID})
	if err != nil || r == nil || r.Code != alipay.CodeSuccess {
		return nil, fmt.Errorf("aipay refund query unconfirmed")
	}
	resp := &payment.RefundResponse{RefundID: req.RefundID, Status: payment.ProviderStatusPending}
	if r.OutRequestNo == "" && r.RefundAmount == "" && r.RefundStatus == "" {
		return resp, nil
	}
	if r.OutTradeNo != req.OrderID || r.TradeNo != req.TradeNo || r.OutRequestNo != req.RefundID || !sameRefundAmount(r.RefundAmount, req.Amount) {
		return nil, fmt.Errorf("aipay refund query mismatch")
	}
	if r.RefundStatus == alipayRefundStatusSucc {
		resp.Status = payment.ProviderStatusSuccess
	}
	return resp, nil
}
