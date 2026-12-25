package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/payment"
)

func paymentAmountMismatch(expected, paid float64) error {
	return fmt.Errorf("amount mismatch: expected %s, got %s", strconv.FormatFloat(expected, 'f', -1, 64), strconv.FormatFloat(paid, 'f', -1, 64))
}

func paymentOrderHasRecordedAmount(order *dbent.PaymentOrder) bool {
	switch order.Status {
	case OrderStatusPending, OrderStatusCancelled, OrderStatusExpired:
		return false
	default:
		return true
	}
}

// Once paid, PayAmount contains the recorded upstream amount. A retry must
// match that amount rather than applying another adjustment to it.
func validateRecordedEasyPayAmount(order *dbent.PaymentOrder, tradeNo string, paid float64) error {
	if !payment.AmountsWithinTolerance(paid, order.PayAmount, 0) {
		return paymentAmountMismatch(order.PayAmount, paid)
	}
	// Once recorded, a real upstream trade number can legitimately equal the
	// merchant's order reference and must still remain immutable on retries.
	if expected := strings.TrimSpace(order.PaymentTradeNo); expected != "" && expected != strings.TrimSpace(tradeNo) {
		return fmt.Errorf("easypay trade_no mismatch with recorded order")
	}
	return nil
}

func validateEasyPayTradeNo(order *dbent.PaymentOrder, tradeNo string) error {
	expected := strings.TrimSpace(order.PaymentTradeNo)
	if expected != "" && expected != order.OutTradeNo && expected != strings.TrimSpace(tradeNo) {
		return fmt.Errorf("easypay trade_no mismatch with recorded order")
	}
	return nil
}

func (s *PaymentService) validateOrderPaymentAmount(ctx context.Context, order *dbent.PaymentOrder, tradeNo string, paid float64, providerKey string) error {
	currency := PaymentOrderCurrency(order)
	if strings.EqualFold(providerKey, payment.TypeEasyPay) {
		if paymentOrderHasRecordedAmount(order) {
			return validateRecordedEasyPayAmount(order, tradeNo, paid)
		}
		if err := validateEasyPayTradeNo(order, tradeNo); err != nil {
			return err
		}
		// Only the instance uniquely bound to this order may supply an
		// adjustment policy. Never borrow a different instance's allowance.
		instance, err := s.getOrderProviderInstance(ctx, order)
		if err != nil {
			return fmt.Errorf("resolve payment amount policy: %w", err)
		}
		if instance != nil {
			prov, err := s.createProviderFromInstance(ctx, instance)
			if err != nil {
				return fmt.Errorf("load payment amount policy: %w", err)
			}
			if validator, ok := prov.(payment.OrderAmountValidator); ok {
				return validator.ValidateOrderAmount(order.PayAmount, paid, currency)
			}
		}
	}
	if !payment.AmountsWithinTolerance(paid, order.PayAmount, paymentAmountToleranceForCurrency(currency)) {
		return paymentAmountMismatch(order.PayAmount, paid)
	}
	return nil
}
