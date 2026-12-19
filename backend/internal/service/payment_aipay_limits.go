package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"entgo.io/ent/dialect"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/ent/paymentproviderinstance"
	"github.com/Wei-Shaw/sub2api/ent/user"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

// The load balancer only sees a snapshot. Serialize reservations for the
// selected user and instance and recheck pending capacity before insert.
func (s *PaymentService) lockAIPayCapacity(ctx context.Context, tx *dbent.Tx, uid int64, cfg *PaymentConfig, sel *payment.InstanceSelection, pay, credit float64) error {
	if !aiPayExactAmount(pay, pay) || !aiPayExactAmount(credit, credit) {
		return infraerrors.BadRequest("INVALID_AMOUNT", "invalid AI Pay charge or balance amount")
	}
	id, err := strconv.ParseInt(sel.InstanceID, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid AI Pay instance")
	}
	iq := tx.PaymentProviderInstance.Query().Where(paymentproviderinstance.IDEQ(id), paymentproviderinstance.ProviderKeyEQ(payment.TypeAIPay), paymentproviderinstance.EnabledEQ(true))
	if paymentAuditDialect(s.entClient) == dialect.Postgres {
		if _, err := tx.User.Query().Where(user.IDEQ(uid)).ForUpdate().Only(ctx); err != nil {
			return fmt.Errorf("reserve AI Pay user: %w", err)
		}
		iq = iq.ForUpdate()
	}
	inst, err := iq.Only(ctx)
	if err != nil {
		return fmt.Errorf("reserve AI Pay instance: %w", err)
	}
	active, err := s.configService.decryptConfig(inst.Config)
	if err != nil || active["appId"] != sel.Config["appId"] || active["sellerId"] != sel.Config["sellerId"] || inst.SupportedTypes != payment.TypeAIPay {
		return infraerrors.Conflict("PAYMENT_PROVIDER_CHANGED", "AI Pay configuration changed")
	}
	var limits payment.InstanceLimits
	if inst.Limits != "" {
		if err := json.Unmarshal([]byte(inst.Limits), &limits); err != nil {
			return infraerrors.BadRequest("INVALID_LIMITS", "invalid AI Pay limits")
		}
	}
	cl := limits[payment.TypeAIPay]
	if (cl.SingleMin > 0 && pay < cl.SingleMin) || (cl.SingleMax > 0 && pay > cl.SingleMax) {
		return infraerrors.BadRequest("INVALID_AMOUNT", "AI Pay amount outside configured limits")
	}
	now := time.Now()
	if cl.DailyLimit > 0 {
		start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		q := tx.PaymentOrder.Query().Where(paymentorder.ProviderInstanceIDEQ(sel.InstanceID), paymentorder.CreatedAtGTE(start), paymentorder.Or(paymentorder.PaidAtNotNil(), paymentorder.StatusEQ(OrderStatusPending)))
		if err := checkAIPayReserved(ctx, q, pay, cl.DailyLimit); err != nil {
			return err
		}
	}
	if cfg.DailyLimit > 0 {
		start := psStartOfDayUTC(now)
		q := tx.PaymentOrder.Query().Where(paymentorder.UserIDEQ(uid), paymentorder.Or(paymentorder.PaidAtGTE(start), paymentorder.And(paymentorder.StatusEQ(OrderStatusPending), paymentorder.CreatedAtGTE(start))))
		if err := checkAIPayReserved(ctx, q, pay, cfg.DailyLimit); err != nil {
			return err
		}
	}
	return nil
}

func checkAIPayReserved(ctx context.Context, q *dbent.PaymentOrderQuery, amount, limit float64) error {
	rows, err := q.Select(paymentorder.FieldPayAmount).All(ctx)
	if err != nil {
		return fmt.Errorf("read AI Pay reservations: %w", err)
	}
	total := decimal.NewFromFloat(amount)
	for _, r := range rows {
		total = total.Add(decimal.NewFromFloat(r.PayAmount))
	}
	if total.GreaterThan(decimal.NewFromFloat(limit)) {
		return infraerrors.TooManyRequests("DAILY_LIMIT_EXCEEDED", "daily limit exceeded")
	}
	return nil
}
