package admin

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/sessiontrace"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type SessionHandler struct {
	Recorder *sessiontrace.Recorder
	pricing  *service.BillingService
	settings service.SettingRepository
}

func NewSessionHandler(db *sql.DB, cfg *config.Config, cipher service.SecretEncryptor, pricing *service.BillingService, settings service.SettingRepository) *SessionHandler {
	return &SessionHandler{Recorder: sessiontrace.NewRecorder(db, cfg.Gateway.SessionRecording, cipher), pricing: pricing, settings: settings}
}

func sessionSince(c *gin.Context) time.Time {
	hours, _ := strconv.Atoi(c.Query("hours"))
	switch hours {
	case 1, 24, 168, 720:
	default:
		hours = 24
	}
	return time.Now().Add(-time.Duration(hours) * time.Hour)
}

func (h *SessionHandler) List(c *gin.Context) {
	uid, _ := strconv.ParseInt(c.Query("user_id"), 10, 64)
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 {
		limit = 200
	}
	search := strings.TrimSpace(c.Query("q"))
	if len(search) > 512 || len(c.Query("client")) > 64 || strings.ContainsRune(search, 0) {
		response.BadRequest(c, "Invalid search")
		return
	}
	data, err := h.Recorder.List(c.Request.Context(), sessiontrace.Query{Since: sessionSince(c), UserID: uid, Client: c.Query("client"), Search: search, Live: c.Query("live") == "true", Limit: min(limit, 2000)})
	if err != nil {
		response.InternalError(c, "Unable to query sessions")
		return
	}
	response.Success(c, data)
}

// Traffic returns per-request metadata. Only Detail opens packet bodies and audits the view.
func (h *SessionHandler) Traffic(c *gin.Context) {
	uid, err := strconv.ParseInt(c.DefaultQuery("user_id", "0"), 10, 64)
	before, client, search := c.Query("before"), c.Query("client"), strings.TrimSpace(c.Query("q"))
	if err != nil || uid < 0 || (before != "" && uuid.Validate(before) != nil) ||
		len(search) > 512 || len(client) > 64 || strings.ContainsRune(search+client, 0) ||
		!utf8.ValidString(search+client) {
		response.BadRequest(c, "Invalid traffic query")
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 {
		limit = 100
	}
	data, err := h.Recorder.Traffic(c.Request.Context(), sessiontrace.Query{
		Since: sessionSince(c), UserID: uid, Client: client, Search: search, Live: c.Query("live") == "true", Limit: min(limit, 200),
	}, before, c.Query("hide_auxiliary") == "true")
	if err != nil {
		response.InternalError(c, "Unable to query model traffic")
		return
	}
	response.Success(c, data)
}

func (h *SessionHandler) Users(c *gin.Context) {
	data, err := h.Recorder.Users(c.Request.Context())
	if err != nil {
		response.InternalError(c, "Unable to query session users")
		return
	}
	response.Success(c, data)
}

func (h *SessionHandler) History(c *gin.Context) {
	session := c.Param("session")
	before := c.Query("before")
	if len(session) != 32 || (before != "" && uuid.Validate(before) != nil) {
		response.BadRequest(c, "Invalid history cursor")
		return
	}
	data, err := h.Recorder.History(c.Request.Context(), session, sessionSince(c), before, 500)
	if err != nil {
		response.InternalError(c, "Unable to load request history")
		return
	}
	response.Success(c, data)
}

func (h *SessionHandler) Detail(c *gin.Context) {
	id := c.Param("id")
	if uuid.Validate(id) != nil {
		response.BadRequest(c, "Invalid recording ID")
		return
	}
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Forbidden(c, "Missing administrator identity")
		return
	}
	d, err := h.Recorder.Detail(c.Request.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		response.NotFound(c, "Session recording not found")
		return
	}
	if err != nil {
		response.InternalError(c, "Unable to open recording")
		return
	}
	first, err := h.Recorder.FirstView(c.Request.Context(), subject.UserID, d.Summary.Session)
	if err != nil {
		response.InternalError(c, "Unable to audit recording access")
		return
	}
	if first {
		middleware.SetAuditExtra(c, map[string]any{"recording_session": d.Summary.Session})
	} else {
		middleware.SkipAudit(c)
	}
	response.Success(c, d)
}

type sessionPrice struct {
	Prefix string  `json:"prefix"`
	Input  float64 `json:"input"`
	Cached float64 `json:"cached"`
	Output float64 `json:"output"`
}

const sessionPriceKey = "gateway_session_estimate_prices"

func (h *SessionHandler) Usage(c *gin.Context) {
	from, e1 := timezone.ParseInLocation(time.DateOnly, c.Query("from"))
	to, e2 := timezone.ParseInLocation(time.DateOnly, c.Query("to"))
	if e1 != nil || e2 != nil || to.Before(from) || to.After(from.AddDate(0, 0, 91)) || to.After(timezone.Now().AddDate(0, 0, 1)) {
		response.BadRequest(c, "Expected a date range of at most 92 days")
		return
	}
	items, pending, err := h.Recorder.Usage(c.Request.Context(), from, to)
	if err != nil {
		response.InternalError(c, "Unable to query model usage")
		return
	}
	// Display-only CNY estimates. Do not write to billing or channel pricing.
	catalog := map[string]sessionPrice{}
	const multiplier = 7.2 * 1_000_000
	for _, item := range items {
		if _, ok := catalog[item.Model]; ok {
			continue
		}
		p := sessionPrice{Prefix: item.Model}
		if h.pricing != nil {
			if price, err := h.pricing.GetModelPricing(item.Model); err == nil && price != nil {
				p.Input = price.InputPricePerToken * multiplier
				p.Cached = price.CacheReadPricePerToken * multiplier
				p.Output = price.OutputPricePerToken * multiplier
			}
		}
		catalog[item.Model] = p
	}
	response.Success(c, gin.H{"items": items, "pending": pending, "catalog": catalog})
}

func (h *SessionHandler) Prices(c *gin.Context) {
	raw, err := h.settings.GetValue(c.Request.Context(), sessionPriceKey)
	var prices = []sessionPrice{}
	if err != nil && !errors.Is(err, service.ErrSettingNotFound) {
		response.InternalError(c, "Unable to load estimates")
		return
	}
	if raw != "" && json.Unmarshal([]byte(raw), &prices) != nil {
		response.InternalError(c, "Invalid saved prices")
		return
	}
	response.Success(c, prices)
}

func validPrices(prices []sessionPrice) bool {
	if prices == nil || len(prices) > 256 {
		return false
	}
	seen := map[string]bool{}
	for i, item := range prices {
		key := strings.ToLower(strings.TrimSpace(item.Prefix))
		if len(key) == 0 || len(key) > 140 || !utf8.ValidString(key) || strings.ContainsAny(key, "\x00\r\n") || seen[key] {
			return false
		}
		seen[key] = true
		prices[i].Prefix = key
		for _, v := range []float64{item.Input, item.Cached, item.Output} {
			if v < 0 || v > 1e9 || math.IsNaN(v) {
				return false
			}
		}
	}
	return true
}

func (h *SessionHandler) UpdatePrices(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10)
	var prices []sessionPrice
	if err := c.ShouldBindJSON(&prices); err != nil || !validPrices(prices) {
		response.BadRequest(c, "Invalid model price list")
		return
	}
	raw, err := json.Marshal(prices)
	if err != nil || h.settings.Set(c.Request.Context(), sessionPriceKey, string(raw)) != nil {
		response.InternalError(c, "Unable to save estimates")
		return
	}
	response.Success(c, prices)
}
