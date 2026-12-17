package service

import (
	"context"
	"fmt"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/payment/provider"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

func aiPayRefundAmount(o *dbent.PaymentOrder, amount float64) (float64, error) {
	if o.OrderType != payment.OrderTypeBalance || o.PaidAt == nil || o.PaymentTradeNo == "" || o.PaymentTradeNo == o.OutTradeNo || o.OutTradeNo == "" ||
		!aiPayExactAmount(amount, amount) || !aiPayExactAmount(o.PayAmount, o.PayAmount) || !aiPayExactAmount(o.Amount, o.Amount) || amount > o.Amount {
		return 0, infraerrors.BadRequest("INVALID_AMOUNT", "invalid AI Pay transaction or refund")
	}
	value := decimal.NewFromFloat(o.PayAmount).Mul(decimal.NewFromFloat(amount)).DivRound(decimal.NewFromFloat(o.Amount), 2).InexactFloat64()
	if value <= 0 || value > o.PayAmount || (amount < o.Amount && value == o.PayAmount) {
		return 0, infraerrors.BadRequest("INVALID_AMOUNT", "unrepresentable AI Pay refund")
	}
	return value, nil
}

// Reserve the balance, persist the request ID and claim the order atomically
// before the first remote call. A timeout may only be followed by a query.
func (s *PaymentService) executeAIPayRefund(ctx context.Context, p *RefundPlan) (*RefundResult, error) {
	o := p.Order
	ga, err := aiPayRefundAmount(o, p.RefundAmount)
	if err != nil {
		return nil, err
	}
	if p.OrderID != o.ID || ga != p.GatewayAmount {
		return nil, fmt.Errorf("inconsistent aipay refund plan")
	}
	inst, err := s.getRefundOrderProviderInstance(ctx, o)
	if err != nil || inst == nil || !inst.RefundEnabled || inst.ProviderKey != payment.TypeAIPay {
		return nil, infraerrors.Forbidden("REFUND_DISABLED", "AI Pay refund is unavailable")
	}
	prov, err := s.createProviderFromInstance(ctx, inst)
	if err != nil || prov.ProviderKey() != payment.TypeAIPay || validateProviderSnapshotMetadata(o, payment.TypeAIPay, providerMerchantIdentityMetadata(prov)) != nil {
		s.writeAuditLog(ctx, o.ID, "REFUND_PROVIDER_METADATA_MISMATCH", "admin", map[string]any{"provider": payment.TypeAIPay})
		return nil, fmt.Errorf("aipay refund merchant unavailable")
	}
	amount := formatGatewayRefundAmount(ga, o)
	id := provider.AIPayRefundID(o.OutTradeNo, amount)
	if err := s.reserveAIPayRefund(ctx, p, id); err != nil {
		return nil, err
	}
	p.deductionHeld = true
	s.invalidateRefundBalanceCache(ctx, o.UserID)
	resp, callErr := prov.Refund(ctx, payment.RefundRequest{TradeNo: o.PaymentTradeNo, OrderID: o.OutTradeNo, Amount: amount, Reason: p.Reason})
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if callErr == nil && resp != nil && resp.RefundID == id {
		switch resp.Status {
		case payment.ProviderStatusSuccess:
			return s.finalizePendingRefundSuccess(finish, p)
		case payment.ProviderStatusFailed:
			return s.finalizeRefundFailed(finish, p, fmt.Errorf("aipay refund rejected"))
		}
	}
	s.writeAuditLog(finish, o.ID, "REFUND_UNCONFIRMED", "admin", map[string]any{"provider": payment.TypeAIPay})
	return &RefundResult{Warning: "AI Pay refund pending confirmation; query before retrying"}, nil
}

func (s *PaymentService) reserveAIPayRefund(ctx context.Context, p *RefundPlan, id string) error {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	ctx = dbent.NewTxContext(ctx, tx)
	n, err := tx.PaymentOrder.Update().Where(paymentorder.IDEQ(p.OrderID), paymentorder.PaymentTypeEQ(payment.TypeAIPay),
		paymentorder.StatusIn(OrderStatusCompleted, OrderStatusRefundRequested),
		paymentorder.StatusEQ(p.Order.Status), paymentorder.UserIDEQ(p.Order.UserID), paymentorder.OutTradeNoEQ(p.Order.OutTradeNo),
		paymentorder.AmountEQ(p.Order.Amount), paymentorder.PayAmountEQ(p.Order.PayAmount), paymentorder.PaymentTradeNoEQ(p.Order.PaymentTradeNo)).
		SetStatus(OrderStatusRefundPending).SetRefundAmount(p.RefundAmount).SetRefundReason(p.Reason).SetForceRefund(p.Force).ClearFailedAt().ClearFailedReason().Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return infraerrors.Conflict("CONFLICT", "refund already claimed or order changed")
	}
	if p.DeductBalance {
		p.DeductionType = payment.DeductionTypeBalance
		p.BalanceToDeduct, err = s.deductAvailableBalance(ctx, p.Order.UserID, p.RefundAmount)
		if err != nil {
			return err
		}
		if !p.Force && p.BalanceToDeduct < p.RefundAmount {
			return infraerrors.Conflict("BALANCE_NOT_ENOUGH", "insufficient balance")
		}
	}
	if err := createPaymentAuditLogTx(ctx, tx.Client(), p.OrderID, "REFUND_PENDING", map[string]any{
		"refundID": id, "refundAmount": p.RefundAmount, "gatewayAmount": p.GatewayAmount, "force": p.Force,
		"deductionHeld": true, "deductionType": p.DeductionType, "balanceDeducted": p.BalanceToDeduct,
	}); err != nil {
		return err
	}
	return tx.Commit()
}
