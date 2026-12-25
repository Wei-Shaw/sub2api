//go:build unit

package provider

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/smartwalle/alipay/v3"
	"github.com/stretchr/testify/require"
)

func TestAIPayRefundRequiresMatchingTransactionAndAmount(t *testing.T) {
	a := &AIPay{Alipay: &Alipay{client: &alipay.Client{}}}
	ctx := context.Background()
	oldRefund, oldQuery := alipayTradeRefund, alipayTradeFastPayRefundQuery
	t.Cleanup(func() { alipayTradeRefund = oldRefund; alipayTradeFastPayRefundQuery = oldQuery })
	req := payment.RefundRequest{OrderID: "order-a", TradeNo: "trade-a", Amount: "1.23"}
	id := AIPayRefundID(req.OrderID, req.Amount)
	good := alipay.TradeRefundRsp{Error: alipay.Error{Code: alipay.CodeSuccess}, FundChange: "Y", RefundFee: "1.23", OutTradeNo: req.OrderID, TradeNo: req.TradeNo}
	result := good
	var callErr error
	alipayTradeRefund = func(_ context.Context, _ *alipay.Client, p alipay.TradeRefund) (*alipay.TradeRefundRsp, error) {
		require.Equal(t, id, p.OutRequestNo)
		return &result, callErr
	}
	r, err := a.Refund(ctx, req)
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusSuccess, r.Status)
	for _, change := range []func(*alipay.TradeRefundRsp){
		func(r *alipay.TradeRefundRsp) { r.RefundFee = "1.24" },
		func(r *alipay.TradeRefundRsp) { r.TradeNo = "other" },
		func(r *alipay.TradeRefundRsp) { r.OutTradeNo = "other" },
		func(r *alipay.TradeRefundRsp) { r.FundChange = "N" },
		func(r *alipay.TradeRefundRsp) { r.Code = "20000" },
	} {
		result = good
		change(&result)
		r, _ = a.Refund(ctx, req)
		require.Equal(t, payment.ProviderStatusPending, r.Status)
	}
	callErr = errors.New("timeout")
	r, err = a.Refund(ctx, req)
	require.Error(t, err)
	require.Equal(t, payment.ProviderStatusPending, r.Status)
	require.Equal(t, id, r.RefundID)
	query := payment.RefundQueryRequest{OrderID: req.OrderID, TradeNo: req.TradeNo, Amount: req.Amount, RefundID: id}
	answer := alipay.TradeFastPayRefundQueryRsp{Error: alipay.Error{Code: alipay.CodeSuccess}, RefundStatus: "REFUND_SUCCESS", OutRequestNo: id, OutTradeNo: req.OrderID, TradeNo: req.TradeNo, RefundAmount: req.Amount}
	alipayTradeFastPayRefundQuery = func(_ context.Context, _ *alipay.Client, p alipay.TradeFastPayRefundQuery) (*alipay.TradeFastPayRefundQueryRsp, error) {
		require.Equal(t, id, p.OutRequestNo)
		return &answer, nil
	}
	r, err = a.QueryRefund(ctx, query)
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusSuccess, r.Status)
	answer.RefundAmount = "1.22"
	_, err = a.QueryRefund(ctx, query)
	require.Error(t, err)
	answer.RefundAmount = req.Amount
	answer.OutRequestNo = "other"
	_, err = a.QueryRefund(ctx, query)
	require.Error(t, err)
	answer.OutRequestNo = id
	answer.TradeNo = "other"
	_, err = a.QueryRefund(ctx, query)
	require.Error(t, err)
	query.RefundID = "other"
	_, err = a.QueryRefund(ctx, query)
	require.Error(t, err)
}
