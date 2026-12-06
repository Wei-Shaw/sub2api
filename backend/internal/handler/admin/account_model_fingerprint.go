package admin

import (
	"errors"
	"io"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type modelFingerprintProbeRequest struct {
	ModelID                string `json:"model_id"`
	RecheckIntervalMinutes int    `json:"recheck_interval_minutes"`
	SkipIsolation          bool   `json:"skip_isolation"`
	ClientVersion          string `json:"client_version"`
}

type modelFingerprintBatchRequest struct {
	AccountIDs             []int64 `json:"account_ids" binding:"required"`
	ModelID                string  `json:"model_id"`
	RecheckIntervalMinutes int     `json:"recheck_interval_minutes"`
	SkipIsolation          bool    `json:"skip_isolation"`
	ClientVersion          string  `json:"client_version"`
}

// GetModelFingerprint handles GET /api/v1/admin/accounts/:id/model-fingerprint
func (h *AccountHandler) GetModelFingerprint(c *gin.Context) {
	if h.openAIModelFingerprint == nil {
		response.ErrorFrom(c, service.ErrOpenAIModelFingerprintUnavailable)
		return
	}
	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || accountID <= 0 {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	res, err := h.openAIModelFingerprint.GetResult(c.Request.Context(), accountID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// ProbeModelFingerprint handles POST /api/v1/admin/accounts/:id/model-fingerprint/probe
func (h *AccountHandler) ProbeModelFingerprint(c *gin.Context) {
	if h.openAIModelFingerprint == nil {
		response.ErrorFrom(c, service.ErrOpenAIModelFingerprintUnavailable)
		return
	}
	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || accountID <= 0 {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	var req modelFingerprintProbeRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	res, err := h.openAIModelFingerprint.ProbeAccount(c.Request.Context(), accountID, service.OpenAIModelFingerprintProbeOptions{
		TargetModel:           req.ModelID,
		RecheckIntervalMinute: req.RecheckIntervalMinutes,
		SkipIsolation:         req.SkipIsolation,
		ClientVersion:         req.ClientVersion,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// ProbeModelFingerprintBatch handles POST /api/v1/admin/accounts/model-fingerprint/batch
func (h *AccountHandler) ProbeModelFingerprintBatch(c *gin.Context) {
	if h.openAIModelFingerprint == nil {
		response.ErrorFrom(c, service.ErrOpenAIModelFingerprintUnavailable)
		return
	}
	var req modelFingerprintBatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if len(req.AccountIDs) == 0 || len(req.AccountIDs) > service.OpenAIModelFingerprintMaxBatchSize {
		response.BadRequest(c, "account_ids must contain between 1 and 20 items")
		return
	}
	seen := make(map[int64]struct{}, len(req.AccountIDs))
	accountIDs := make([]int64, 0, len(req.AccountIDs))
	for _, accountID := range req.AccountIDs {
		if accountID <= 0 {
			response.BadRequest(c, "account_ids must contain positive IDs")
			return
		}
		if _, exists := seen[accountID]; exists {
			continue
		}
		seen[accountID] = struct{}{}
		accountIDs = append(accountIDs, accountID)
	}
	results := h.openAIModelFingerprint.ProbeAccounts(c.Request.Context(), accountIDs, service.OpenAIModelFingerprintProbeOptions{
		TargetModel:           req.ModelID,
		RecheckIntervalMinute: req.RecheckIntervalMinutes,
		SkipIsolation:         req.SkipIsolation,
		ClientVersion:         req.ClientVersion,
	})
	response.Success(c, gin.H{"results": results})
}

// ClearModelFingerprintIsolation handles DELETE /api/v1/admin/accounts/:id/model-fingerprint/isolation
func (h *AccountHandler) ClearModelFingerprintIsolation(c *gin.Context) {
	if h.openAIModelFingerprint == nil {
		response.ErrorFrom(c, service.ErrOpenAIModelFingerprintUnavailable)
		return
	}
	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || accountID <= 0 {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	res, err := h.openAIModelFingerprint.ClearIsolation(c.Request.Context(), accountID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}
