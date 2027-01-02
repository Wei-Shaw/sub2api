package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"net/http"
	"path"
	"strconv"
	"strings"
)

func (h *AccountHandler) NumericFP(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if c.GetHeader("X-API-Key") != "" {
		response.Error(c, 403, "请使用管理员登录")
		return
	}
	s := h.accountTestService
	ctx := c.Request.Context()
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	switch path.Base(c.FullPath()) {
	case "fingerprints":
		data, err := s.FPView(ctx)
		if err != nil {
			response.Error(c, 500, "无法读取指纹库")
			return
		}
		response.Success(c, data)
	case "warnings":
		parts := strings.Split(c.Query("ids"), ",")
		if len(parts) > 500 {
			response.BadRequest(c, "单次最多查询 500 个账号")
			return
		}
		ids := make([]int64, 0, len(parts))
		for _, v := range parts {
			id, err := strconv.ParseInt(v, 10, 64)
			if err != nil || id <= 0 {
				response.BadRequest(c, "账号编号无效")
				return
			}
			ids = append(ids, id)
		}
		warnings, err := s.FPWarnings(ctx, ids)
		if err != nil {
			response.Error(c, 500, "无法读取指纹警告")
			return
		}
		response.Success(c, warnings)
	case "profile":
		var p service.FPProfile
		var err error
		if c.Request.Method == "GET" {
			v, _ := strconv.Atoi(c.Query("version"))
			p, err = s.FPGet(ctx, service.FPKey{Model: c.Query("model"), Effort: c.Query("effort"), Suite: service.FPSuite}, v)
		} else {
			if c.ShouldBindJSON(&p) != nil {
				response.BadRequest(c, "指纹集格式错误")
				return
			}
			p, err = s.FPSave(ctx, p)
		}
		if err != nil {
			response.BadRequest(c, err.Error())
			return
		}
		response.Success(c, p)
	case "schedule":
		var q service.FPPlanEdit
		if c.ShouldBindJSON(&q) != nil {
			response.BadRequest(c, "计划参数错误")
			return
		}
		if err := s.FPEditPlan(ctx, q); err != nil {
			response.BadRequest(c, err.Error())
			return
		}
		response.Success(c, true)
	case "probe":
		var q service.FPRequest
		if c.ShouldBindJSON(&q) != nil {
			response.BadRequest(c, "检测参数错误")
			return
		}
		log, err := s.FPCheck(ctx, q)
		if err != nil {
			response.BadRequest(c, err.Error())
			return
		}
		response.Success(c, log)
	}
}
