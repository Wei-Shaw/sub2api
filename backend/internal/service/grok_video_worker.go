package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

type grokVideoKeys interface {
	APIKeyQuotaUpdater
	GetByID(ctx context.Context, id int64) (*APIKey, error)
}

type grokVideoWorker struct {
	gateway *OpenAIGatewayService
	queue   GrokVideoSettlementQueue
	keys    grokVideoKeys
}

// StartGrokVideoSettlement starts one bounded consumer per gateway instance.
// The returned function cancels status requests and waits for outstanding writes.
func (s *OpenAIGatewayService) StartGrokVideoSettlement(keys *APIKeyService) func() {
	if s == nil || keys == nil {
		return func() {}
	}
	queue, ok := s.cache.(GrokVideoSettlementQueue)
	if !ok {
		return func() {}
	}
	worker := grokVideoWorker{gateway: s, queue: queue, keys: keys}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				worker.runBatch(ctx)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (w *grokVideoWorker) runBatch(ctx context.Context) {
	now := time.Now()
	lease := now.Add(2 * time.Minute)
	leaseCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	keys, err := w.queue.LeaseGrokVideoSettlements(leaseCtx, now, lease, 4)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("grok_media.video_settlement_lease_failed", "error", err)
		}
		return
	}
	var wg sync.WaitGroup
	for _, key := range keys {
		wg.Go(func() {
			defer func() {
				if recover() != nil {
					slog.Error("grok_media.video_settlement_panic", "task", key)
				}
			}()
			jobCtx, stop := context.WithTimeout(ctx, 30*time.Second)
			defer stop()
			w.process(jobCtx, key, lease)
		})
	}
	wg.Wait()
}

func (w *grokVideoWorker) process(ctx context.Context, key string, lease time.Time) {
	// Only split the owner prefix. Upstream task IDs may themselves contain colons.
	parts := strings.SplitN(key, ":", 3)
	if len(parts) != 3 {
		w.retry(ctx, key, lease, 0)
		return
	}
	userID, _ := strconv.ParseInt(parts[0], 10, 64)
	apiKeyID, _ := strconv.ParseInt(parts[1], 10, 64)
	taskID := parts[2]
	if grokVideoPendingBillingKey(taskID, userID, apiKeyID) != key {
		w.retry(ctx, key, lease, 0)
		return
	}
	pending, err := w.gateway.LoadGrokVideoPendingBilling(ctx, taskID, userID, apiKeyID)
	if err != nil {
		slog.Warn("grok_media.video_settlement_load_failed", "task", key)
		return // visibility timeout retries cache failures
	}
	if pending == nil || pending.Settlement == nil {
		slog.Error("grok_media.video_settlement_unresolved", "task", key, "reason", "snapshot expired or unavailable")
		w.retry(ctx, key, lease, 0)
		return
	}
	settled, err := w.check(ctx, taskID, userID, apiKeyID, pending)
	if errors.Is(err, errGrokVideoTerminal) {
		w.retry(ctx, key, lease, 0)
		return
	}
	// A successful usage write has already acknowledged the leased job.
	if settled {
		return
	}
	age := GrokVideoE2EDuration(pending.CreatedAt, time.Now())
	delay := 30 * time.Second
	if age > 5*time.Minute {
		delay = 2 * time.Minute
	}
	if age > 30*time.Minute {
		delay = 15 * time.Minute
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("grok_media.video_settlement_retry", "task", key, "account_id", pending.Settlement.AccountID, "reason", err)
		if delay < time.Minute {
			delay = time.Minute
		}
	}
	w.retry(ctx, key, lease, delay)
}

func (w *grokVideoWorker) retry(ctx context.Context, key string, lease time.Time, delay time.Duration) {
	var next time.Time
	if delay > 0 {
		next = time.Now().Add(delay)
	}
	if err := w.queue.RetryGrokVideoSettlement(ctx, key, lease, next); err != nil && ctx.Err() == nil {
		slog.Warn("grok_media.video_settlement_reschedule_failed", "task", key)
	}
}

// check uses the accepting account only. It never resubmits a generation,
// downloads video content, or switches a subscription job to balance billing.
func (w *grokVideoWorker) check(ctx context.Context, taskID string, userID, apiKeyID int64, pending *GrokVideoPendingBilling) (bool, error) {
	job := pending.Settlement
	key, err := w.keys.GetByID(ctx, apiKeyID)
	if err != nil || key == nil || key.ID != apiKeyID || key.UserID != userID || key.User == nil || key.User.ID != userID ||
		derefGroupID(key.GroupID) != job.GroupID || (job.GroupID > 0 && (key.Group == nil || key.Group.ID != job.GroupID)) {
		return false, errors.New("billing owner unavailable or changed")
	}
	s := w.gateway
	account, err := s.accountRepo.GetByID(ctx, job.AccountID)
	if err != nil || account == nil || account.ID != job.AccountID || !account.IsGrok() || !account.IsSchedulable() || !account.matchesSchedulingGroup(key.GroupID) {
		return false, errors.New("original account unavailable or changed")
	}
	var sub *UserSubscription
	if job.SubscriptionID > 0 {
		if key.Group == nil || !key.Group.IsSubscriptionType() || s.userSubRepo == nil {
			return false, errors.New("subscription group unavailable")
		}
		sub, err = s.userSubRepo.GetByID(ctx, job.SubscriptionID)
		if err != nil || sub == nil || sub.ID != job.SubscriptionID || sub.UserID != userID || sub.GroupID != job.GroupID {
			return false, errors.New("original subscription unavailable or changed")
		}
	}
	body, err := s.fetchGrokVideoStatus(ctx, account, taskID)
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, "status").String())) {
	case "failed", "expired", "cancelled", "canceled":
		return false, errGrokVideoTerminal
	}
	status := ExtractGrokVideoBillingFromStatusBody(body, nil, taskID)
	if status == nil {
		return false, nil
	}
	result, err := s.PrepareGrokVideoCompletion(ctx, taskID, userID, apiKeyID, status, pending)
	if err != nil {
		return false, errors.New("billing claim unavailable")
	}
	if result == nil {
		return false, nil
	}
	err = s.RecordUsage(ctx, &OpenAIRecordUsageInput{
		Result:             result,
		APIKey:             key,
		User:               key.User,
		Account:            account,
		Subscription:       sub,
		InboundEndpoint:    job.InboundEndpoint,
		UpstreamEndpoint:   job.UpstreamEndpoint,
		RequestPayloadHash: HashUsageRequestPayload([]byte(taskID)),
		APIKeyService:      w.keys,
		QuotaPlatform:      job.QuotaPlatform,
		ChannelUsageFields: ChannelUsageFields{OriginalModel: pending.OriginalModel, ChannelMappedModel: pending.Model},
	})
	if finishErr := s.FinishGrokVideoBilling(ctx, result, taskID, userID, apiKeyID, err == nil); finishErr != nil {
		return false, errors.New("billing acknowledgement failed")
	}
	if err != nil {
		return false, errors.New("usage write failed")
	}
	return true, nil
}

var errGrokVideoTerminal = errors.New("video failed or expired")

func (s *OpenAIGatewayService) fetchGrokVideoStatus(ctx context.Context, account *Account, taskID string) ([]byte, error) {
	slot, err := s.tryAcquireAccountSlot(ctx, account.ID, account.Concurrency)
	if err != nil || slot == nil || !slot.Acquired {
		return nil, errors.New("account busy")
	}
	defer slot.ReleaseFunc()
	token, _, err := s.getRequestCredential(ctx, nil, account)
	if err != nil {
		return nil, errors.New("credential unavailable")
	}
	req, proxy, err := s.newGrokVideoStatusRequest(ctx, account, token, taskID)
	if err != nil {
		return nil, errors.New("invalid status endpoint")
	}
	resp, err := s.httpUpstream.Do(req, proxy, account.ID, account.Concurrency)
	if err != nil {
		return nil, errors.New("status request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("status response HTTP %d", resp.StatusCode)
	}
	body, err := readUpstreamResponseBodyLimited(resp.Body, min(resolveUpstreamResponseReadLimit(s.cfg), 1<<20))
	if err != nil || !gjson.ValidBytes(body) {
		return nil, errors.New("invalid status response")
	}
	return body, nil
}
