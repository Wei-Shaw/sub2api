package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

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
	if err := h.adminService.UpdateAccountExtra(ctx, account.ID, map[string]any{
		service.DegradeCheckSuspectExtraKey: service.BuildDegradeSuspectMarker(account, result),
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

// SetDegradeCheckServices 注入降智检测服务与自动检测调度器（由 wire 装配）。
func (h *AccountHandler) SetDegradeCheckServices(
	degradeCheck *service.AccountDegradeCheckService,
	runner *service.AccountDegradeCheckRunnerService,
) {
	if degradeCheck != nil {
		h.degradeCheck = degradeCheck
	}
	h.degradeCheckRunner = runner
}

// GetDegradeCheckAutoSettings 返回自动降智检测的全局配置。
// GET /api/v1/admin/accounts/degrade-check/settings
func (h *AccountHandler) GetDegradeCheckAutoSettings(c *gin.Context) {
	if h.degradeCheckRunner == nil {
		response.ErrorFrom(c, service.ErrDegradeCheckRunnerUnavailable)
		return
	}
	settings, err := h.degradeCheckRunner.GetSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, settings)
}

// UpdateDegradeCheckAutoSettings 更新自动降智检测的全局配置。
// PUT /api/v1/admin/accounts/degrade-check/settings
func (h *AccountHandler) UpdateDegradeCheckAutoSettings(c *gin.Context) {
	if h.degradeCheckRunner == nil {
		response.ErrorFrom(c, service.ErrDegradeCheckRunnerUnavailable)
		return
	}
	var req service.DegradeCheckAutoSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if err := h.degradeCheckRunner.UpdateSettings(c.Request.Context(), &req); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	settings, err := h.degradeCheckRunner.GetSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, settings)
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
