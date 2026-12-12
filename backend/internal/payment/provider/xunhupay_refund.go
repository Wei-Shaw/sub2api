package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/payment"
)

// Refund requests a full original-route refund by merchant order number.
func (p *XunhuPay) Refund(ctx context.Context, req payment.RefundRequest) (*payment.RefundResponse, error) {
	amount, err := xunhuMinorAmount(req.Amount)
	original, originalErr := xunhuMinorAmount(req.OriginalAmount)
	if err != nil || originalErr != nil || amount != original {
		return nil, errors.New("xunhupay requires a full refund of the original charge")
	}
	if !xunhuOrderNumber.MatchString(req.OrderID) {
		return nil, errors.New("xunhupay invalid merchant order reference")
	}
	reason := []rune(strings.TrimSpace(xunhuTitle.Replace(req.Reason)))
	params := map[string]string{"trade_order_id": req.OrderID}
	if len(reason) > 0 {
		params["reason"] = string(reason[:min(len(reason), 80)])
	}
	result, err := p.request(ctx, "/payment/refund.html", params)
	if errors.Is(err, errXunhuRejected) {
		return nil, err
	}
	if err != nil {
		// The POST may have reached the gateway. Keep the order pending instead of retrying it.
		return &payment.RefundResponse{Status: payment.ProviderStatusPending}, err
	}
	pending := &payment.RefundResponse{RefundID: result.RefundID, Status: payment.ProviderStatusPending}
	if result.OrderID != req.OrderID || (result.OpenOrderID != "" && result.OpenOrderID != req.TradeNo) {
		return pending, errors.New("xunhupay refund response does not identify the requested order")
	}
	switch result.RefundStatus {
	case "CD":
		refunded, err := xunhuMinorAmount(result.RefundFee.String())
		if err != nil || refunded != amount {
			return pending, errors.New("xunhupay refund amount does not match the original charge")
		}
		return &payment.RefundResponse{RefundID: result.RefundID, Status: payment.ProviderStatusRefunded}, nil
	case "RD":
		return pending, nil
	case "UD", "OD":
		return nil, fmt.Errorf("xunhupay refund was not completed (status %s)", result.RefundStatus)
	default:
		return pending, fmt.Errorf("xunhupay returned an unknown refund status %q", result.RefundStatus)
	}
}

// QueryRefund only finalizes an explicit refund result. A payment query's status
// CD can mean cancelled, and is insufficient proof of a completed refund.
func (p *XunhuPay) QueryRefund(ctx context.Context, req payment.RefundQueryRequest) (*payment.RefundResponse, error) {
	result, err := p.query(ctx, req.OrderID)
	if err != nil {
		return nil, err
	}
	pending := &payment.RefundResponse{RefundID: req.RefundID, Status: payment.ProviderStatusPending}
	if result.OpenOrderID != req.TradeNo || req.TradeNo == "" {
		return pending, nil
	}
	if req.RefundID != "" && result.RefundID != "" && req.RefundID != result.RefundID {
		return pending, nil
	}
	switch result.RefundStatus {
	case "CD":
		expected, expectedErr := xunhuMinorAmount(req.Amount)
		amount, err := xunhuMinorAmount(result.RefundFee.String())
		if err == nil && expectedErr == nil && expected == amount {
			return &payment.RefundResponse{RefundID: result.RefundID, Status: payment.ProviderStatusRefunded}, nil
		}
	case "UD":
		// A prior failed refund can still be reported on the same merchant order.
		if req.RefundID != "" && req.RefundID == result.RefundID {
			return &payment.RefundResponse{RefundID: result.RefundID, Status: payment.ProviderStatusFailed}, nil
		}
	}
	return pending, nil
}
