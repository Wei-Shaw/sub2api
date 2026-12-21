package service

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
)

// GrokVideoSettlement pins the billing and routing identities at acceptance.
// The pending key already names the user, API key and task. Never persist
// credentials, prompts, client headers or signed video URLs in the queue.
type GrokVideoSettlement struct {
	AccountID        int64  `json:"account_id"`
	GroupID          int64  `json:"group_id,omitempty"`
	SubscriptionID   int64  `json:"subscription_id,omitempty"`
	QuotaPlatform    string `json:"quota_platform,omitempty"`
	InboundEndpoint  string `json:"inbound_endpoint,omitempty"`
	UpstreamEndpoint string `json:"upstream_endpoint,omitempty"`
}

// GrokVideoSettlementQueue extends the gateway cache with leased due work.
// Keep compatibility with existing pending snapshots and Seedance receipts.
type GrokVideoSettlementQueue interface {
	ScheduleGrokVideoSettlement(ctx context.Context, key string, payload []byte, ttl time.Duration, at time.Time) error
	LeaseGrokVideoSettlements(ctx context.Context, now, until time.Time, limit int) ([]string, error)
	// A zero next time removes a terminal or expired job.
	RetryGrokVideoSettlement(ctx context.Context, key string, lease, next time.Time) error
	ClaimGrokVideoSettlement(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	// A zero billedTTL releases the claim for retry after a failed write.
	FinishGrokVideoSettlement(ctx context.Context, key, token string, billedTTL time.Duration) error
}

// PrepareGrokVideoCompletion is shared by status, content and background checks.
// It returns nil if another observer is already recording this completion.
func (s *OpenAIGatewayService) PrepareGrokVideoCompletion(
	ctx context.Context, taskRequestID string, userID, apiKeyID int64, statusResult *OpenAIForwardResult, pending *GrokVideoPendingBilling,
) (*OpenAIForwardResult, error) {
	key := grokVideoPendingBillingKey(taskRequestID, userID, apiKeyID)
	if key == "" || statusResult == nil || statusResult.VideoCount <= 0 {
		return nil, nil
	}
	var claimed bool
	var token string
	var err error
	if queue, ok := s.cache.(GrokVideoSettlementQueue); ok && pending != nil && pending.Settlement != nil {
		token = uuid.NewString()
		claimed, err = queue.ClaimGrokVideoSettlement(ctx, key, token, 3*time.Minute)
	} else {
		claimed, err = s.ClaimGrokVideoBilling(ctx, taskRequestID, userID, apiKeyID)
	}
	if err != nil || !claimed {
		return nil, err
	}
	// Re-merge with pending: resolution is request-only; model/duration fill gaps.
	merged := *statusResult
	merged.grokVideoClaim = token
	if pending != nil {
		if strings.TrimSpace(merged.Model) == "" {
			merged.Model = firstNonEmpty(pending.BillingModel, pending.Model, pending.OriginalModel)
		}
		if strings.TrimSpace(merged.BillingModel) == "" {
			merged.BillingModel = firstNonEmpty(pending.BillingModel, pending.Model, merged.Model)
		}
		if strings.TrimSpace(merged.UpstreamModel) == "" {
			merged.UpstreamModel = pending.UpstreamModel
		}
		// Official status omits resolution — always prefer create request.
		if strings.TrimSpace(pending.VideoResolution) != "" {
			merged.VideoResolution = pending.VideoResolution
		}
		if merged.VideoDurationSeconds <= 0 {
			merged.VideoDurationSeconds = pending.VideoDurationSeconds
		}
	}
	if strings.TrimSpace(merged.Model) == "" {
		merged.Model = "grok-imagine-video"
	}
	if strings.TrimSpace(merged.BillingModel) == "" {
		merged.BillingModel = merged.Model
	}
	// A status response can name the output asset or even a per-poll ID.
	// Use the accepted task ID for every path, including content downloads.
	merged.ResponseID = taskRequestID
	merged.RequestID = StableGrokVideoBillingRequestID(taskRequestID)
	merged.VideoCount = 1
	// Pure video: do not keep legacy ImageCount (avoids image-path heuristics).
	merged.ImageCount = 0
	// Official default resolution is 480p when the create request omitted it.
	merged.VideoResolution = NormalizeVideoBillingResolutionOrDefault(merged.VideoResolution)
	// Official default duration is 8s when neither status nor create provided it.
	merged.VideoDurationSeconds = NormalizeVideoBillingDurationSecondsOrDefault(merged.VideoDurationSeconds)
	// E2E latency for async video: create accept → this discovery of done+url.
	// Bill on discovery, including background checks. Duration
	// must not be only the single discovery hop (~hundreds of ms).
	if pending != nil {
		if e2e := GrokVideoE2EDuration(pending.CreatedAt, time.Now()); e2e > 0 {
			merged.Duration = e2e
		}
	}
	return &merged, nil
}

// FinishGrokVideoBilling runs after the usage write, even when a client or
// worker has been cancelled. A crash before this point leaves a short lease.
func (s *OpenAIGatewayService) FinishGrokVideoBilling(ctx context.Context, result *OpenAIForwardResult, taskID string, userID, apiKeyID int64, billed bool) error {
	if result.grokVideoClaim == "" && billed {
		return nil
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if queue, ok := s.cache.(GrokVideoSettlementQueue); ok && result.grokVideoClaim != "" {
		var ttl time.Duration
		if billed {
			ttl = grokVideoBilledClaimTTL(s.cfg)
		}
		return queue.FinishGrokVideoSettlement(finishCtx, grokVideoPendingBillingKey(taskID, userID, apiKeyID), result.grokVideoClaim, ttl)
	}
	return s.ReleaseGrokVideoBilling(finishCtx, taskID, userID, apiKeyID)
}
