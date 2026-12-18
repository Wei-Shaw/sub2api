package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// degradeCheckSampler 把可能为 nil 的账号测试服务安全地转成取样器接口，
// 避免 typed-nil 让接口非空、导致 OAuth 取样路径在 nil 指针上调用。
func degradeCheckSampler(accountTestService *service.AccountTestService) service.DegradeCheckSampler {
	if accountTestService == nil {
		return nil
	}
	return accountTestService
}

// DegradeCheck 对账号上游执行一轮模型指纹（降智）检测。
// POST /api/v1/admin/accounts/:id/degrade-check
//
// 支持凭 base_url + api_key 直连上游的账号（apikey / upstream）以及 OpenAI OAuth 账号。
// 结果是参考库内的封闭集合排序，仅供参考，不构成模型身份证明。
//
// 判定为「疑似降智」（第一候选与实际请求的模型名对不上）时，会自动写入账号标记并停调度；
// 标记只能通过 ClearDegradeSuspect 手动解除。
func (h *AccountHandler) DegradeCheck(c *gin.Context) {
	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid account ID")
		return
	}

	var req service.DegradeCheckRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	if h.adminService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Admin service unavailable")
		return
	}
	account, err := h.adminService.GetAccount(c.Request.Context(), accountID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	if h.degradeCheck == nil {
		response.Error(c, http.StatusServiceUnavailable, "Degrade check service unavailable")
		return
	}

	result, err := h.degradeCheck.Check(c.Request.Context(), account, req)
	if err != nil {
		var inputErr *service.DegradeCheckInputError
		if errors.As(err, &inputErr) {
			response.BadRequest(c, inputErr.Message)
			return
		}
		response.Error(c, http.StatusInternalServerError, err.Error())
		return
	}

	if result.DegradeSuspect {
		if err := h.markDegradeSuspect(c.Request.Context(), account, result); err != nil {
			// 标记失败不影响检测结果本身，只记录日志，由管理员手动处理。
			slog.Error("degrade_check_mark_suspect_failed", "account_id", account.ID, "error", err)
		}
	}

	response.Success(c, result)
}

// markDegradeSuspect 写入疑似降智标记并停调度。
func (h *AccountHandler) markDegradeSuspect(ctx context.Context, account *service.Account, result *service.DegradeCheckResult) error {
	marker := map[string]any{
		"requested_model": result.Model,
		"effective_model": result.EffectiveModel,
		"prediction":      result.Prediction,
		"prediction_name": result.PredictionName,
		"decision":        result.Decision,
		"probability":     result.Probability,
		"detected_at":     time.Now().Format(time.RFC3339),
		"bank_built_at":   result.BankBuiltAt,
		// 记录调度是否由本次检测关闭，解除时只恢复自己关掉的那部分。
		"schedulable_disabled_by_check": account.Schedulable,
	}
	if err := h.adminService.UpdateAccountExtra(ctx, account.ID, map[string]any{
		service.DegradeCheckSuspectExtraKey: marker,
	}); err != nil {
		return err
	}
	if account.Schedulable {
		if _, err := h.adminService.SetAccountSchedulable(ctx, account.ID, false); err != nil {
			return err
		}
	}
	return nil
}

// ClearDegradeSuspect 解除疑似降智标记，并在标记是由检测关闭调度时恢复调度。
// POST /api/v1/admin/accounts/:id/clear-degrade-suspect
func (h *AccountHandler) ClearDegradeSuspect(c *gin.Context) {
	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	if h.adminService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Admin service unavailable")
		return
	}

	ctx := c.Request.Context()
	account, err := h.adminService.GetAccount(ctx, accountID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	var marker map[string]any
	if account.Extra != nil {
		if raw, ok := account.Extra[service.DegradeCheckSuspectExtraKey].(map[string]any); ok {
			marker = raw
		}
	}

	if err := h.adminService.UpdateAccountExtra(ctx, accountID, map[string]any{
		service.DegradeCheckSuspectExtraKey: nil,
	}); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	if disabledByCheck, _ := marker["schedulable_disabled_by_check"].(bool); disabledByCheck {
		if _, err := h.adminService.SetAccountSchedulable(ctx, accountID, true); err != nil {
			response.ErrorFrom(c, err)
			return
		}
	}

	updated, err := h.adminService.GetAccount(ctx, accountID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, h.buildAccountResponseWithRuntime(ctx, updated))
}
