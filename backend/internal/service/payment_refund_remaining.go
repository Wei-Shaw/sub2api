package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

func CanRefundBalanceRemainder(order *dbent.PaymentOrder) bool {
	providerKey := psStringValue(order.ProviderKey)
	if snapshot := psOrderProviderSnapshot(order); snapshot != nil && snapshot.ProviderKey != "" {
		providerKey = snapshot.ProviderKey
	}
	return order.Status == OrderStatusPartiallyRefunded && order.OrderType == payment.OrderTypeBalance &&
		strings.TrimSpace(order.PaymentTradeNo) != "" && strings.TrimSpace(order.OutTradeNo) != "" &&
		order.RefundAmount > 0 && roundedBalanceRefundAmount(order.Amount-order.RefundAmount) > 0 &&
		remainingGatewayRefundAmount(order, order.RefundAmount, PaymentOrderCurrency(order)) > 0 &&
		supportsRemainingBalanceRefund(providerKey)
}

func supportsRemainingBalanceRefund(providerKey string) bool {
	switch providerKey {
	case payment.TypeAlipay, payment.TypeWxpay, payment.TypeStripe, payment.TypeAirwallex:
		return true
	default:
		return false
	}
}

func roundedBalanceRefundAmount(amount float64) float64 {
	return math.Round(amount*100) / 100
}

func remainingGatewayRefundAmount(order *dbent.PaymentOrder, settledAmount float64, currency string) float64 {
	full := calculateGatewayRefundAmount(order.Amount, order.PayAmount, order.Amount, currency)
	settled := calculateGatewayRefundAmount(order.Amount, order.PayAmount, settledAmount, currency)
	return full - settled
}

// Legacy orders round refund_amount to two decimals after submitting the
// provider amount. The success audit retains the exact original input.
func (s *PaymentService) previouslySettledRefundAmount(ctx context.Context, order *dbent.PaymentOrder) (float64, error) {
	logEntry, err := s.entClient.PaymentAuditLog.Query().
		Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(order.ID, 10)), paymentauditlog.ActionEQ("REFUND_SUCCESS")).
		Order(paymentauditlog.ByID(sql.OrderDesc())).First(ctx)
	if err != nil && !dbent.IsNotFound(err) {
		return 0, err
	}
	var detail struct {
		RefundAmount float64 `json:"refundAmount"`
	}
	if logEntry == nil || json.Unmarshal([]byte(logEntry.Detail), &detail) != nil ||
		detail.RefundAmount <= 0 || roundedBalanceRefundAmount(detail.RefundAmount) != order.RefundAmount {
		return 0, infraerrors.BadRequest("INVALID_AMOUNT", "prior refund amount could not be verified from the order audit")
	}
	return detail.RefundAmount, nil
}

func refundQueryAmount(order *dbent.PaymentOrder, plan *RefundPlan) float64 {
	if plan.previousRefundAmount > 0 {
		return plan.GatewayAmount
	}
	return order.RefundAmount
}

// payment_audit_logs has a unique (order_id, action) index, and the first refund
// already owns REFUND_PENDING/REFUND_SUCCESS/REFUND_FAILED. Each remainder attempt
// therefore records its rows under actions suffixed with its request id.
const (
	remainingRefundPendingAction        = "REMAINING_REFUND_PENDING:"
	remainingRefundSuccessAction        = "REMAINING_REFUND_SUCCESS:"
	remainingRefundFailedAction         = "REMAINING_REFUND_FAILED:"
	remainingRefundRollbackFailedAction = "REMAINING_REFUND_ROLLBACK_FAILED:"
)

func newRemainingRefundRequestID(order *dbent.PaymentOrder) string {
	return "r" + strconv.FormatInt(order.UpdatedAt.UnixNano(), 36)
}

func remainingRefundRequestID(plan *RefundPlan) string {
	if plan.previousRefundAmount <= 0 {
		return ""
	}
	return plan.remainingRequestID
}

// refundAuditAction keeps the first-refund action names and namespaces the
// remainder attempt's actions.
func refundAuditAction(plan *RefundPlan, firstRefundAction, remainingPrefix string) string {
	if plan.previousRefundAmount <= 0 {
		return firstRefundAction
	}
	return remainingPrefix + plan.remainingRequestID
}

func (s *PaymentService) executeRemainingBalanceRefund(ctx context.Context, p *RefundPlan) (*RefundResult, error) {
	if err := s.claimRemainingBalanceRefund(ctx, p); err != nil {
		return nil, err
	}
	s.invalidateRefundBalanceCache(ctx, p.Order.UserID)

	resp, gatewayErr := s.gwRefund(ctx, p)
	// Persist the gateway outcome even if the caller disconnected mid-request.
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	result, err := s.markRefundPending(settleCtx, p, resp)
	if err != nil {
		return nil, err
	}
	p.deductionHeld = true
	if gatewayErr != nil {
		return s.finalizeRefundFailed(settleCtx, p, gatewayErr)
	}
	if resp.Status == payment.ProviderStatusSuccess || resp.Status == payment.ProviderStatusRefunded {
		return s.finalizePendingRefundSuccess(settleCtx, p)
	}
	return result, nil
}

func (s *PaymentService) claimRemainingBalanceRefund(ctx context.Context, p *RefundPlan) error {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return fmt.Errorf("begin remaining refund: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	txCtx := dbent.NewTxContext(ctx, tx)
	claimed, err := tx.PaymentOrder.Update().
		Where(paymentorder.IDEQ(p.OrderID), paymentorder.StatusEQ(OrderStatusPartiallyRefunded),
			paymentorder.RefundAmountEQ(p.previousRefundAmount)).
		SetStatus(OrderStatusRefundPending).
		Save(txCtx)
	if err != nil {
		return fmt.Errorf("claim remaining refund: %w", err)
	}
	if claimed == 0 {
		return infraerrors.Conflict("CONFLICT", "order status changed")
	}
	if err := verifyRemainingRefundAttempt(txCtx, tx.Client(), p); err != nil {
		return err
	}
	deducted, err := s.deductAvailableBalance(txCtx, p.Order.UserID, p.RefundAmount)
	if err != nil {
		return fmt.Errorf("deduct remaining balance: %w", err)
	}
	if math.Abs(deducted-p.RefundAmount) > 1e-8 {
		return infraerrors.BadRequest("INSUFFICIENT_BALANCE", "available balance no longer covers the remaining refund")
	}
	p.BalanceToDeduct = deducted
	detail, err := pendingRefundAuditJSON(p, nil)
	if err != nil {
		return err
	}
	audit, err := tx.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(p.OrderID, 10)).
		SetAction(remainingRefundPendingAction + p.remainingRequestID).SetOperator("admin").SetDetail(string(detail)).Save(txCtx)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	p.pendingAuditID = audit.ID
	return nil
}

func verifyRemainingRefundAttempt(ctx context.Context, client *dbent.Client, p *RefundPlan) error {
	if p.previousRefundAmount <= 0 {
		return nil
	}
	svc := PaymentService{entClient: client}
	detail, err := svc.latestRefundPendingDetail(ctx, p.OrderID)
	if err != nil {
		return err
	}
	if detail.auditID != p.pendingAuditID {
		return infraerrors.Conflict("CONFLICT", "refund attempt changed")
	}
	return nil
}
