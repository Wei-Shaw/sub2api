package routes

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// RegisterGatewayRoutes 注册 API 网关路由（Claude/OpenAI/Gemini 兼容）
func RegisterGatewayRoutes(
	r *gin.Engine,
	h *handler.Handlers,
	apiKeyAuth middleware.APIKeyAuthMiddleware,
	apiKeyService *service.APIKeyService,
	subscriptionService *service.SubscriptionService,
	opsService *service.OpsService,
	settingService *service.SettingService,
	compositeResolver *service.CompositeRouteResolver,
	cfg *config.Config,
) {
	bodyMemoryBudget := pkghttputil.NewBodyMemoryBudget(cfg.Gateway.RequestBodyMemoryBudgetBytes)
	bodyLimit := middleware.RequestBodyLimit(cfg.Gateway.MaxBodySize, bodyMemoryBudget)
	textBodyLimit := middleware.RequestBodyLimit(cfg.Gateway.TextMaxBodySize, bodyMemoryBudget)
	// 分组链上的中间件（白名单、字段歧义检查、合成路由）会在 handler 之前读完
	// 请求体，路由级的上限来不及生效；纯文本入口的上限必须在分组层按路由选择。
	textBodyRoutes := map[string]bool{
		"/v1/systemone":                   true,
		"/v1/alpha/search":                true,
		"/v1/embeddings":                  true,
		"/backend-api/codex/alpha/search": true,
	}
	groupBodyLimit := func(c *gin.Context) {
		if textBodyRoutes[c.FullPath()] {
			textBodyLimit(c)
			return
		}
		bodyLimit(c)
	}
	clientRequestID := middleware.ClientRequestID()
	opsErrorLogger := handler.OpsErrorLoggerMiddleware(opsService)
	endpointNorm := handler.InboundEndpointMiddleware()
	var videoReadEnabled func(context.Context, *service.APIKey) bool
	if h != nil && h.OpenAIGateway != nil {
		videoReadEnabled = h.OpenAIGateway.IsVideoReadBridgeEnabledForAPIKey
	}
	compositeTarget := compositeTargetPlatformMiddleware(compositeResolver, videoReadEnabled)
	compositeGeminiTarget := compositeGeminiTargetPlatformMiddleware(compositeResolver)

	// 未分组 Key 拦截中间件（按协议格式区分错误响应）
	requireGroupAnthropic := middleware.RequireGroupAssignment(settingService, middleware.AnthropicErrorWriter)
	requireGroupGoogle := middleware.RequireGroupAssignment(settingService, middleware.GoogleErrorWriter)

	// 分组级模型白名单准入：在 apiKeyAuth 之后、compositeTarget 之前，
	// 保证校验发生在合成路由改写与调度之前，且只看客户端书写的模型名。
	groupModelAllowlist := middleware.GroupModelAllowlist()

	// 请求体字段歧义拒绝：同名字段重复且取值不一致（如两个不同的 model）时，
	// 计费读到的值和实际转发的值会分叉。对所有分组生效，紧跟在白名单准入之后、
	// 合成路由改写之前，白名单的拒绝响应保持不变。
	rejectConflictingFields := middleware.RejectConflictingRequestFields()

	// 单目标与账号池统一走 dispatcher：池候选全属 OpenAI 兼容族进 OpenAI
	// CountTokens，其余（跨族池 / 非兼容族单目标）落通用网关。
	countTokensHandler := func(c *gin.Context) {
		dispatchOpenAICompatibleCountTokens(c, h.OpenAIGateway.CountTokens, h.OpenAIGateway.GrokCountTokens, h.Gateway.CountTokens)
	}
	codexModelsHandler := func(c *gin.Context) {
		dispatchCodexModelsGateway(c, h.OpenAIGateway.CodexModels, h.Gateway.CodexModels)
	}
	modelsHandler := func(c *gin.Context) {
		// The download UI selects the manifest format without pinning a client
		// version; the service then uses its automatically maintained identity.
		if c.Query("format") == "codex" || c.Query("client_version") != "" {
			codexModelsHandler(c)
			return
		}
		h.Gateway.Models(c)
	}
	isOpenAIOnlyEndpointGatewayPlatform := func(c *gin.Context) bool {
		return getGroupPlatform(c) == service.PlatformOpenAI
	}
	imagesHandler := func(c *gin.Context) {
		switch getGroupPlatform(c) {
		case service.PlatformOpenAI:
			h.OpenAIGateway.Images(c)
		case service.PlatformGrok:
			h.OpenAIGateway.GrokImages(c)
		default:
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
			c.JSON(http.StatusNotFound, gin.H{
				"error": gin.H{
					"type":    "not_found_error",
					"message": "Images API is not supported for this platform",
				},
			})
		}
	}
	videoGenerationHandler := func(c *gin.Context) {
		// Video status/content lookups below already allow Composite groups; keep
		// task creation aligned so composite keys that route to Grok accounts can
		// submit video generation jobs.
		if platform := getGroupPlatform(c); platform == service.PlatformGrok || platform == service.PlatformComposite {
			h.OpenAIGateway.GrokVideoGeneration(c)
			return
		}
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
		c.JSON(http.StatusNotFound, gin.H{
			"error": gin.H{
				"type":    "not_found_error",
				"message": "Videos API is not supported for this platform",
			},
		})
	}
	videoStatusHandler := func(c *gin.Context) {
		// Video status requests do not carry a model, so composite groups cannot
		// be resolved by compositeTargetPlatformMiddleware. Route them through
		// the Grok handler and let scheduler/account selection enforce capacity.
		if getGroupPlatform(c) == service.PlatformGrok || getGroupPlatform(c) == service.PlatformComposite {
			h.OpenAIGateway.GrokVideoStatus(c)
			return
		}
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
		c.JSON(http.StatusNotFound, gin.H{
			"error": gin.H{
				"type":    "not_found_error",
				"message": "Videos API is not supported for this platform",
			},
		})
	}
	videoContentHandler := func(c *gin.Context) {
		// Video content requests do not carry a model, so composite groups cannot
		// be resolved by compositeTargetPlatformMiddleware. Route them through
		// the Grok handler just like video status lookups.
		if getGroupPlatform(c) == service.PlatformGrok || getGroupPlatform(c) == service.PlatformComposite {
			h.OpenAIGateway.GrokVideoContent(c)
			return
		}
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
		c.JSON(http.StatusNotFound, gin.H{
			"error": gin.H{
				"type":    "not_found_error",
				"message": "Videos API is not supported for this platform",
			},
		})
	}
	videoEditHandler := func(c *gin.Context) {
		if getGroupPlatform(c) == service.PlatformGrok {
			h.OpenAIGateway.GrokVideoEdit(c)
			return
		}
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
		c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Videos API is not supported for this platform"}})
	}
	videoExtensionHandler := func(c *gin.Context) {
		if getGroupPlatform(c) == service.PlatformGrok {
			h.OpenAIGateway.GrokVideoExtension(c)
			return
		}
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
		c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Videos API is not supported for this platform"}})
	}
	// /responses/*subpath 的子路径会被转发到上游同名端点之后，因此在入口就拒掉
	// 不可转发的子路径，不让它进入调度与转发流程。可转发的判定见
	// service.IsForwardableOpenAIResponsesRequestPath 及 upstream_path_guard.go。
	guardResponsesSubpath := func(next gin.HandlerFunc) gin.HandlerFunc {
		return func(c *gin.Context) {
			if !service.IsForwardableOpenAIResponsesRequestPath(c) {
				service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalPolicyDenied)
				c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
					"error": gin.H{
						"type":    "not_found_error",
						"message": "Unsupported responses subpath",
					},
				})
				return
			}
			if service.IsOpenAIResponsesInputTokensRequestPath(c) {
				if isOpenAIResponsesCompatibleGatewayPlatform(c) {
					h.OpenAIGateway.ResponsesInputTokens(c)
					return
				}
				service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
				c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
					"error": gin.H{
						"type":    "not_found_error",
						"message": "Responses input_tokens is not supported for this platform",
					},
				})
				return
			}
			next(c)
		}
	}

	// API网关（Claude API兼容）
	gateway := r.Group("/v1")
	gateway.Use(groupBodyLimit)
	gateway.Use(clientRequestID)
	gateway.Use(opsErrorLogger)
	gateway.Use(endpointNorm)
	gateway.Use(gin.HandlerFunc(apiKeyAuth))
	gateway.GET("/sub2api/billing", h.Gateway.KeyBillingInfo)
	gateway.Use(groupModelAllowlist)
	gateway.Use(rejectConflictingFields)
	gateway.Use(compositeTarget)
	gateway.Use(requireGroupAnthropic)
	{
		// /v1/messages: auto-route based on group platform
		gateway.POST("/messages", func(c *gin.Context) {
			dispatchOpenAICompatibleGateway(c, h.OpenAIGateway.Messages, h.Gateway.Messages)
		})
		// System One carries only JSON text; groupBodyLimit applies the text body limit.
		gateway.POST("/systemone", h.Gateway.SystemOne)
		// /v1/messages/count_tokens: OpenAI bridges upstream, Grok estimates
		// locally, and Anthropic-compatible platforms retain their existing path.
		gateway.POST("/messages/count_tokens", countTokensHandler)
		// Codex CLI / Codex app refresh their model picker from the provider's
		// /models endpoint with client_version (client negotiation) or
		// format=codex (automatic download catalog). Other clients keep the
		// OpenAI-style list.
		gateway.GET("/models", modelsHandler)
		// Single-model discovery never selects the Codex client_version manifest.
		gateway.GET("/models/:model", h.Gateway.Models)
		gateway.GET("/usage", h.Gateway.Usage)
		gateway.POST("/live", h.OpenAIGateway.Live)
		gateway.GET("/live/:call_id", h.OpenAIGateway.LiveSideband)
		// OpenAI Responses API: auto-route based on group platform
		gateway.POST("/responses", func(c *gin.Context) {
			dispatchOpenAICompatibleGateway(c, h.OpenAIGateway.Responses, h.Gateway.Responses)
		})
		gateway.POST("/responses/*subpath", guardResponsesSubpath(func(c *gin.Context) {
			dispatchOpenAICompatibleGateway(c, h.OpenAIGateway.Responses, h.Gateway.Responses)
		}))
		gateway.POST("/alpha/search", h.OpenAIGateway.AlphaSearch)
		gateway.GET("/responses", func(c *gin.Context) {
			h.OpenAIGateway.ResponsesWebSocket(c)
		})
		// OpenAI Chat Completions API: auto-route based on group platform
		gateway.POST("/chat/completions", func(c *gin.Context) {
			dispatchOpenAICompatibleGateway(c, h.OpenAIGateway.ChatCompletions, h.Gateway.ChatCompletions)
		})
		gateway.POST("/embeddings", func(c *gin.Context) {
			if !isOpenAIOnlyEndpointGatewayPlatform(c) {
				service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
				c.JSON(http.StatusNotFound, gin.H{
					"error": gin.H{
						"type":    "not_found_error",
						"message": "Embeddings API is not supported for this platform",
					},
				})
				return
			}
			h.OpenAIGateway.Embeddings(c)
		})
		gateway.POST("/images/generations", imagesHandler)
		gateway.POST("/images/edits", imagesHandler)
		gateway.POST("/images/generations/async", h.AsyncImage.Submit)
		gateway.POST("/images/edits/async", h.AsyncImage.Submit)
		gateway.GET("/images/tasks/:task_id", h.AsyncImage.Get)
		gateway.POST("/images/batches", h.BatchImage.Submit)
		gateway.GET("/images/batches", h.BatchImage.List)
		gateway.GET("/images/batches/models", h.BatchImage.Models)
		gateway.GET("/images/batches/:id", h.BatchImage.Get)
		gateway.GET("/images/batches/:id/items", h.BatchImage.Items)
		gateway.GET("/images/batches/:id/items/:custom_id/content", h.BatchImage.ItemContent)
		gateway.GET("/images/batches/:id/download", h.BatchImage.Download)
		gateway.POST("/images/batches/:id/cancel", h.BatchImage.Cancel)
		gateway.DELETE("/images/batches/:id", h.BatchImage.DeleteRecord)
		gateway.DELETE("/images/batches/:id/outputs", h.BatchImage.DeleteOutputs)
		// OpenAI-compatible clients may create through /videos; xAI receives the
		// canonical /videos/generations route inside the Grok media forwarder.
		gateway.POST("/videos", videoGenerationHandler)
		gateway.POST("/videos/generations", videoGenerationHandler)
		gateway.POST("/videos/edits", videoEditHandler)
		gateway.POST("/videos/extensions", videoExtensionHandler)
		gateway.GET("/videos/generations/:request_id/content", videoContentHandler)
		gateway.GET("/videos/edits/:request_id/content", videoContentHandler)
		gateway.GET("/videos/extensions/:request_id/content", videoContentHandler)
		gateway.GET("/videos/generations/:request_id", videoStatusHandler)
		gateway.GET("/videos/edits/:request_id", videoStatusHandler)
		gateway.GET("/videos/extensions/:request_id", videoStatusHandler)
		gateway.GET("/videos/:request_id", videoStatusHandler)
		gateway.GET("/videos/:request_id/content", videoContentHandler)

		// xAI Voice APIs (Grok platform only): HTTP TTS/STT + Realtime WS.
		// Not part of the creation-center product surface — gateway relay only.
		voiceHandler := func(endpoint string) gin.HandlerFunc {
			return func(c *gin.Context) {
				if getGroupPlatform(c) != service.PlatformGrok {
					service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
					c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Voice API is not supported for this platform"}})
					return
				}
				h.OpenAIGateway.GrokVoice(c, endpoint)
			}
		}
		gateway.POST("/tts", voiceHandler("tts"))
		gateway.POST("/stt", voiceHandler("stt"))
		gateway.POST("/custom-voices", voiceHandler("custom-voices"))
		customVoicePathHandler := func(c *gin.Context) {
			if getGroupPlatform(c) != service.PlatformGrok {
				service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
				c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Voice API is not supported for this platform"}})
				return
			}
			h.OpenAIGateway.GrokVoice(c, grokCustomVoiceEndpoint(c))
		}
		gateway.GET("/custom-voices", voiceHandler("custom-voices"))
		gateway.GET("/custom-voices/:voice_id/audio", customVoicePathHandler)
		gateway.GET("/custom-voices/:voice_id", customVoicePathHandler)
		gateway.PATCH("/custom-voices/:voice_id", customVoicePathHandler)
		gateway.DELETE("/custom-voices/:voice_id", customVoicePathHandler)
		gateway.GET("/realtime", func(c *gin.Context) {
			if getGroupPlatform(c) != service.PlatformGrok {
				service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
				c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Realtime API is not supported for this platform"}})
				return
			}
			h.OpenAIGateway.GrokRealtime(c)
		})
		gateway.POST("/web_search", func(c *gin.Context) {
			if getGroupPlatform(c) != service.PlatformGrok {
				service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
				c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Web Search API is not supported for this platform"}})
				return
			}
			h.Gateway.WebSearch(c)
		})
		gateway.POST("/x_search", func(c *gin.Context) {
			if getGroupPlatform(c) != service.PlatformGrok {
				service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
				c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "X Search API is not supported for this platform"}})
				return
			}
			h.Gateway.XSearch(c)
		})

		// DeepSeek 独立工具接口（DeepSeek 平台专属）：/v1/tools/* 与 /v1/files*。
		// POST /v1/files 与 DELETE /v1/files/:file_id 同时是上游 video_read 暂存
		// 视频上传的路径，同一方法+路径不能重复注册，按分组平台分流：deepseek
		// 分组与带 anthropic-beta files-api-2025-04-14 头的 composite 请求走
		// DeepSeek 文件管理；其余 composite 请求在中继对该 API Key 开启时走上游
		// 暂存上传、关闭时走 DeepSeek 文件管理；其他平台一律走上游暂存上传
		// （与上游行为一致，中继关闭时 404 Files API is not enabled）。
		// GET /files* 仅挂 DeepSeek；只挂 /v1 组，不加根路径别名。
		// OCR/ASR/files 上传可能是大 multipart，沿用组级 bodyLimit，不收紧 textBodyLimit。
		deepseekToolsGate := func(handler gin.HandlerFunc) gin.HandlerFunc {
			return func(c *gin.Context) {
				if platform := getGroupPlatform(c); platform != service.PlatformDeepseek && platform != service.PlatformComposite {
					service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
					c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "DeepSeek tools API is not supported for this platform"}})
					return
				}
				handler(c)
			}
		}
		gatewayFilesHandler := func(deepseekHandler, upstreamHandler gin.HandlerFunc) gin.HandlerFunc {
			gatedDeepseekHandler := deepseekToolsGate(deepseekHandler)
			return func(c *gin.Context) {
				platform := getGroupPlatform(c)
				videoBridgeEnabled := false
				if platform == service.PlatformComposite {
					videoBridgeEnabled = h.OpenAIGateway.IsVideoReadBridgeEnabledForRequest(c)
				}
				if gatewayFilesRouteUsesDeepseek(platform, hasAnthropicFilesBetaHeader(c), videoBridgeEnabled) {
					gatedDeepseekHandler(c)
					return
				}
				upstreamHandler(c)
			}
		}
		gateway.POST("/tools/search", deepseekToolsGate(func(c *gin.Context) { h.OpenAIGateway.DeepseekTools(c, "search") }))
		gateway.POST("/tools/fetch", deepseekToolsGate(func(c *gin.Context) { h.OpenAIGateway.DeepseekTools(c, "fetch") }))
		gateway.POST("/tools/ocr", deepseekToolsGate(func(c *gin.Context) { h.OpenAIGateway.DeepseekTools(c, "ocr") }))
		gateway.POST("/tools/asr", deepseekToolsGate(func(c *gin.Context) { h.OpenAIGateway.DeepseekTools(c, "asr") }))
		gateway.POST("/tools/tts", deepseekToolsGate(func(c *gin.Context) { h.OpenAIGateway.DeepseekTools(c, "tts") }))
		gateway.POST("/files", gatewayFilesHandler(
			func(c *gin.Context) { h.OpenAIGateway.DeepseekTools(c, "files_create") },
			h.OpenAIGateway.UploadVideoFile,
		))
		gateway.GET("/files", deepseekToolsGate(func(c *gin.Context) { h.OpenAIGateway.DeepseekTools(c, "files_list") }))
		gateway.GET("/files/:file_id", deepseekToolsGate(func(c *gin.Context) { h.OpenAIGateway.DeepseekTools(c, "files_get/"+c.Param("file_id")) }))
		gateway.DELETE("/files/:file_id", gatewayFilesHandler(
			func(c *gin.Context) { h.OpenAIGateway.DeepseekTools(c, "files_delete/"+c.Param("file_id")) },
			h.OpenAIGateway.DeleteVideoFile,
		))
	}

	// Gemini 原生 API 兼容层（Gemini SDK/CLI 直连）
	gemini := r.Group("/v1beta")
	gemini.Use(bodyLimit)
	gemini.Use(clientRequestID)
	gemini.Use(opsErrorLogger)
	gemini.Use(endpointNorm)
	gemini.Use(middleware.APIKeyAuthWithSubscriptionGoogle(apiKeyService, subscriptionService, cfg))
	gemini.Use(groupModelAllowlist)
	gemini.Use(rejectConflictingFields)
	gemini.Use(compositeGeminiTarget)
	gemini.Use(requireGroupGoogle)
	{
		gemini.GET("/models", h.Gateway.GeminiV1BetaListModels)
		gemini.GET("/models/:model", h.Gateway.GeminiV1BetaGetModel)
		// Gin treats ":" as a param marker, but Gemini uses "{model}:{action}" in the same segment.
		gemini.POST("/models/*modelAction", h.Gateway.GeminiV1BetaModels)
		gemini.POST("/interactions", h.Gateway.GeminiV1BetaInteractions)
		// 显式上下文缓存：网关自管资源 ID 与账号绑定，list/get 只读本地记录。
		gemini.POST("/cachedContents", h.Gateway.GeminiCachedContentsCreate)
		gemini.GET("/cachedContents", h.Gateway.GeminiCachedContentsList)
		gemini.GET("/cachedContents/:cacheID", h.Gateway.GeminiCachedContentsGet)
		gemini.PATCH("/cachedContents/:cacheID", h.Gateway.GeminiCachedContentsPatch)
		gemini.DELETE("/cachedContents/:cacheID", h.Gateway.GeminiCachedContentsDelete)
	}

	// OpenAI Responses API（不带v1前缀的别名）— auto-route based on group platform
	responsesHandler := func(c *gin.Context) {
		dispatchOpenAICompatibleGateway(c, h.OpenAIGateway.Responses, h.Gateway.Responses)
	}
	// 根路径别名共用中间件链：白名单准入在 apiKeyAuth 之后、compositeTarget
	// 之前，避免逐条路由手工维护链导致漏挂。
	rootRoute := func(method, path string, limit gin.HandlerFunc, handler gin.HandlerFunc) {
		r.Handle(method, path, limit, clientRequestID, opsErrorLogger, endpointNorm, gin.HandlerFunc(apiKeyAuth), groupModelAllowlist, rejectConflictingFields, compositeTarget, requireGroupAnthropic, handler)
	}
	for _, prefix := range []string{"/api/v3", "/v3", "/v1", ""} {
		rootRoute(http.MethodPost, prefix+"/contents/generations/tasks", bodyLimit, h.OpenAIGateway.SeedanceTasks)
		rootRoute(http.MethodGet, prefix+"/contents/generations/tasks/:task_id", bodyLimit, h.OpenAIGateway.SeedanceTasks)
		rootRoute(http.MethodDelete, prefix+"/contents/generations/tasks/:task_id", bodyLimit, h.OpenAIGateway.SeedanceTasks)
	}
	rootRoute(http.MethodPost, "/responses", bodyLimit, responsesHandler)
	rootRoute(http.MethodPost, "/responses/*subpath", bodyLimit, guardResponsesSubpath(responsesHandler))
	rootRoute(http.MethodPost, "/files", bodyLimit, h.OpenAIGateway.UploadVideoFile)
	rootRoute(http.MethodDelete, "/files/:file_id", bodyLimit, h.OpenAIGateway.DeleteVideoFile)
	rootRoute(http.MethodPost, "/alpha/search", textBodyLimit, h.OpenAIGateway.AlphaSearch)
	rootRoute(http.MethodGet, "/responses", bodyLimit, func(c *gin.Context) {
		h.OpenAIGateway.ResponsesWebSocket(c)
	})
	rootRoute(http.MethodGet, "/models", bodyLimit, modelsHandler)
	rootRoute(http.MethodGet, "/models/:model", bodyLimit, h.Gateway.Models)
	rootRoute(http.MethodPost, "/messages/count_tokens", bodyLimit, countTokensHandler)
	codexDirect := r.Group("/backend-api/codex")
	codexDirect.Use(groupBodyLimit, clientRequestID, opsErrorLogger, endpointNorm, gin.HandlerFunc(apiKeyAuth), groupModelAllowlist, rejectConflictingFields, compositeTarget, requireGroupAnthropic)
	{
		codexDirect.POST("/realtime/calls", h.OpenAIGateway.Live)
		codexDirect.GET("/:call_id", h.OpenAIGateway.LiveSideband)
		codexDirect.POST("/responses", responsesHandler)
		codexDirect.POST("/responses/*subpath", guardResponsesSubpath(responsesHandler))
		codexDirect.POST("/alpha/search", h.OpenAIGateway.AlphaSearch)
		codexDirect.GET("/responses", func(c *gin.Context) {
			h.OpenAIGateway.ResponsesWebSocket(c)
		})
		codexDirect.GET("/models", codexModelsHandler)
	}
	// OpenAI Chat Completions API（不带v1前缀的别名）— auto-route based on group platform
	rootRoute(http.MethodPost, "/chat/completions", bodyLimit, func(c *gin.Context) {
		dispatchOpenAICompatibleGateway(c, h.OpenAIGateway.ChatCompletions, h.Gateway.ChatCompletions)
	})
	rootRoute(http.MethodPost, "/embeddings", textBodyLimit, func(c *gin.Context) {
		if !isOpenAIOnlyEndpointGatewayPlatform(c) {
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
			c.JSON(http.StatusNotFound, gin.H{
				"error": gin.H{
					"type":    "not_found_error",
					"message": "Embeddings API is not supported for this platform",
				},
			})
			return
		}
		h.OpenAIGateway.Embeddings(c)
	})
	rootRoute(http.MethodPost, "/images/generations", bodyLimit, imagesHandler)
	rootRoute(http.MethodPost, "/images/edits", bodyLimit, imagesHandler)
	rootRoute(http.MethodPost, "/images/generations/async", bodyLimit, h.AsyncImage.Submit)
	rootRoute(http.MethodPost, "/images/edits/async", bodyLimit, h.AsyncImage.Submit)
	rootRoute(http.MethodGet, "/images/tasks/:task_id", bodyLimit, h.AsyncImage.Get)
	rootRoute(http.MethodPost, "/videos", bodyLimit, videoGenerationHandler)
	rootRoute(http.MethodPost, "/videos/generations", bodyLimit, videoGenerationHandler)
	rootRoute(http.MethodPost, "/videos/edits", bodyLimit, videoEditHandler)
	rootRoute(http.MethodPost, "/videos/extensions", bodyLimit, videoExtensionHandler)
	rootRoute(http.MethodGet, "/videos/generations/:request_id/content", bodyLimit, videoContentHandler)
	rootRoute(http.MethodGet, "/videos/edits/:request_id/content", bodyLimit, videoContentHandler)
	rootRoute(http.MethodGet, "/videos/extensions/:request_id/content", bodyLimit, videoContentHandler)
	rootRoute(http.MethodGet, "/videos/generations/:request_id", bodyLimit, videoStatusHandler)
	rootRoute(http.MethodGet, "/videos/edits/:request_id", bodyLimit, videoStatusHandler)
	rootRoute(http.MethodGet, "/videos/extensions/:request_id", bodyLimit, videoStatusHandler)
	rootRoute(http.MethodGet, "/videos/:request_id", bodyLimit, videoStatusHandler)
	rootRoute(http.MethodGet, "/videos/:request_id/content", bodyLimit, videoContentHandler)

	rootVoiceHandler := func(endpoint string) gin.HandlerFunc {
		return func(c *gin.Context) {
			if getGroupPlatform(c) != service.PlatformGrok {
				service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
				c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Voice API is not supported for this platform"}})
				return
			}
			h.OpenAIGateway.GrokVoice(c, endpoint)
		}
	}
	rootRoute(http.MethodPost, "/tts", bodyLimit, rootVoiceHandler("tts"))
	rootRoute(http.MethodPost, "/stt", bodyLimit, rootVoiceHandler("stt"))
	rootRoute(http.MethodPost, "/custom-voices", bodyLimit, rootVoiceHandler("custom-voices"))
	rootCustomVoicePathHandler := func(c *gin.Context) {
		if getGroupPlatform(c) != service.PlatformGrok {
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
			c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Voice API is not supported for this platform"}})
			return
		}
		h.OpenAIGateway.GrokVoice(c, grokCustomVoiceEndpoint(c))
	}
	rootRoute(http.MethodGet, "/custom-voices", bodyLimit, rootVoiceHandler("custom-voices"))
	rootRoute(http.MethodGet, "/custom-voices/:voice_id/audio", bodyLimit, rootCustomVoicePathHandler)
	rootRoute(http.MethodGet, "/custom-voices/:voice_id", bodyLimit, rootCustomVoicePathHandler)
	rootRoute(http.MethodPatch, "/custom-voices/:voice_id", bodyLimit, rootCustomVoicePathHandler)
	rootRoute(http.MethodDelete, "/custom-voices/:voice_id", bodyLimit, rootCustomVoicePathHandler)
	rootRoute(http.MethodGet, "/realtime", bodyLimit, func(c *gin.Context) {
		if getGroupPlatform(c) != service.PlatformGrok {
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
			c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Realtime API is not supported for this platform"}})
			return
		}
		h.OpenAIGateway.GrokRealtime(c)
	})
	rootRoute(http.MethodPost, "/web_search", bodyLimit, func(c *gin.Context) {
		if getGroupPlatform(c) != service.PlatformGrok {
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
			c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Web Search API is not supported for this platform"}})
			return
		}
		h.Gateway.WebSearch(c)
	})
	rootRoute(http.MethodPost, "/x_search", bodyLimit, func(c *gin.Context) {
		if getGroupPlatform(c) != service.PlatformGrok {
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
			c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "X Search API is not supported for this platform"}})
			return
		}
		h.Gateway.XSearch(c)
	})

	// Antigravity 模型列表
	r.GET("/antigravity/models", gin.HandlerFunc(apiKeyAuth), requireGroupAnthropic, h.Gateway.AntigravityModels)

	// Antigravity 专用路由（仅使用 antigravity 账户，不混合调度）
	antigravityV1 := r.Group("/antigravity/v1")
	antigravityV1.Use(bodyLimit)
	antigravityV1.Use(clientRequestID)
	antigravityV1.Use(opsErrorLogger)
	antigravityV1.Use(endpointNorm)
	antigravityV1.Use(middleware.ForcePlatform(service.PlatformAntigravity))
	antigravityV1.Use(gin.HandlerFunc(apiKeyAuth))
	antigravityV1.Use(groupModelAllowlist)
	antigravityV1.Use(rejectConflictingFields)
	antigravityV1.Use(requireGroupAnthropic)
	{
		antigravityV1.POST("/messages", h.Gateway.Messages)
		antigravityV1.POST("/messages/count_tokens", h.Gateway.CountTokens)
		antigravityV1.GET("/models", h.Gateway.AntigravityModels)
		antigravityV1.GET("/usage", h.Gateway.Usage)
	}

	antigravityV1Beta := r.Group("/antigravity/v1beta")
	antigravityV1Beta.Use(bodyLimit)
	antigravityV1Beta.Use(clientRequestID)
	antigravityV1Beta.Use(opsErrorLogger)
	antigravityV1Beta.Use(endpointNorm)
	antigravityV1Beta.Use(middleware.ForcePlatform(service.PlatformAntigravity))
	antigravityV1Beta.Use(middleware.APIKeyAuthWithSubscriptionGoogle(apiKeyService, subscriptionService, cfg))
	antigravityV1Beta.Use(groupModelAllowlist)
	antigravityV1Beta.Use(rejectConflictingFields)
	antigravityV1Beta.Use(requireGroupGoogle)
	{
		antigravityV1Beta.GET("/models", h.Gateway.GeminiV1BetaListModels)
		antigravityV1Beta.GET("/models/:model", h.Gateway.GeminiV1BetaGetModel)
		antigravityV1Beta.POST("/models/*modelAction", h.Gateway.GeminiV1BetaModels)
	}

}

func dispatchCodexModelsGateway(c *gin.Context, openAIHandler, generatedHandler gin.HandlerFunc) {
	if getGroupPlatform(c) == service.PlatformOpenAI {
		openAIHandler(c)
		return
	}
	generatedHandler(c)
}

// getGroupPlatform extracts the group platform from the API Key stored in context.
func getGroupPlatform(c *gin.Context) string {
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey.Group == nil {
		return ""
	}
	if apiKey.Group.Platform == service.PlatformComposite {
		if platform, ok := service.ResolvedTargetPlatformFromContext(c.Request.Context()); ok {
			return platform
		}
	}
	return apiKey.Group.Platform
}

// isOpenAICompatibleGatewayFamilyPlatform 报告单个平台是否经 OpenAI 网关转发
// （openai、grok 与多协议 API Key 供应商，见平台清单）。
func isOpenAICompatibleGatewayFamilyPlatform(platform string) bool {
	return domain.UsesOpenAIGateway(platform)
}

// compositePoolCandidatePlatforms 返回 composite 账号池请求的候选平台集合；
// 非池请求（未写池候选）返回 false。与 service pool 语义一致：已有明确
// resolved endpoint pin（如 Gemini fallback、显式 single 决策）时按 single
// 处理——候选数据保留在 ctx 但不作为活跃池。
func compositePoolCandidatePlatforms(c *gin.Context) ([]string, bool) {
	if c == nil || c.Request == nil {
		return nil, false
	}
	if _, resolved := service.ResolvedTargetPlatformFromContext(c.Request.Context()); resolved {
		return nil, false
	}
	candidates := service.CompositeCandidatePlatformsFromContext(c.Request.Context())
	if len(candidates) == 0 {
		return nil, false
	}
	return candidates, true
}

// writeCompositeRouteAdmissionError 按实际入站 endpoint 选择错误信封：
// messages 系列（Anthropic 协议入口）沿用 {"type":"error","error":{...}}，
// 其余 OpenAI 端点沿用 {"error":{...}}，随后 Abort。
func writeCompositeRouteAdmissionError(c *gin.Context, status int, message string) {
	service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalModelConfiguration)
	envelope := gin.H{"error": gin.H{"type": "invalid_request_error", "message": message}}
	if c.Request != nil && c.Request.URL != nil && strings.Contains(c.Request.URL.Path, "/messages") {
		envelope = gin.H{"type": "error", "error": gin.H{"type": "invalid_request_error", "message": message}}
	}
	c.JSON(status, envelope)
	c.Abort()
}

// isCompositeOpenAIFamilyPool 报告账号池候选是否全部属于 OpenAI 兼容族。
// 池的 handler 家族只由族归属决定，与池大小无关。
func isCompositeOpenAIFamilyPool(candidates []string) bool {
	if len(candidates) == 0 {
		return false
	}
	for _, platform := range candidates {
		if !isOpenAICompatibleGatewayFamilyPlatform(platform) {
			return false
		}
	}
	return true
}

// isOpenAIResponsesCompatibleGatewayPlatform 报告请求是否应进入 OpenAI 兼容族
// handler。账号池请求没有单一目标平台：池候选全部属于兼容族才进入，混入其他
// 族的池返回 false 落通用网关（generic handler 按选中账号的协议能力分发，
// 不再显式拒绝），不允许按池大小或猜测选族。
func isOpenAIResponsesCompatibleGatewayPlatform(c *gin.Context) bool {
	if candidates, ok := compositePoolCandidatePlatforms(c); ok {
		return isCompositeOpenAIFamilyPool(candidates)
	}
	return isOpenAICompatibleGatewayFamilyPlatform(getGroupPlatform(c))
}

// dispatchOpenAICompatibleGateway 把文本端点（messages/responses/chat
// completions）路由进 OpenAI 兼容族：账号池候选全部属于兼容族 → OpenAI 网关；
// 其余（跨族池 / 全原生协议族池）落通用网关——generic handler 在池激活时按
// 选中账号的协议能力分发转发，不信任「一定有 anthropic 能力」；单目标沿用
// 既有族判断落通用网关。
func dispatchOpenAICompatibleGateway(c *gin.Context, openAIHandler, genericHandler gin.HandlerFunc) {
	if candidates, ok := compositePoolCandidatePlatforms(c); ok {
		if isCompositeOpenAIFamilyPool(candidates) {
			openAIHandler(c)
			return
		}
		genericHandler(c)
		return
	}
	if isOpenAICompatibleGatewayFamilyPlatform(getGroupPlatform(c)) {
		openAIHandler(c)
		return
	}
	genericHandler(c)
}

// dispatchOpenAICompatibleCountTokens 沿用 count_tokens 的既有语义：openai 与
// 国产兼容供应商走 OpenAI CountTokens，grok 走本地估算；账号池候选全部属于
// 兼容族时进入 OpenAI CountTokens（沿用其原有端点能力/不支持语义），其余池落
// 通用 CountTokens（generic 链路对不可计数账号按排除重选处理）。
func dispatchOpenAICompatibleCountTokens(c *gin.Context, compatibleHandler, grokHandler, genericHandler gin.HandlerFunc) {
	if candidates, ok := compositePoolCandidatePlatforms(c); ok {
		if isCompositeOpenAIFamilyPool(candidates) {
			compatibleHandler(c)
			return
		}
		genericHandler(c)
		return
	}
	switch platform := getGroupPlatform(c); {
	case platform == service.PlatformGrok:
		grokHandler(c)
	case isOpenAICompatibleGatewayFamilyPlatform(platform):
		compatibleHandler(c)
	default:
		genericHandler(c)
	}
}

func compositeTargetPlatformMiddleware(
	resolver *service.CompositeRouteResolver,
	videoReadEnabled ...func(context.Context, *service.APIKey) bool,
) gin.HandlerFunc {
	if resolver == nil {
		resolver = service.NewCompositeRouteResolver(nil)
	}
	var isVideoReadEnabled func(context.Context, *service.APIKey) bool
	if len(videoReadEnabled) > 0 {
		isVideoReadEnabled = videoReadEnabled[0]
	}
	return func(c *gin.Context) {
		apiKey, ok := middleware.GetAPIKeyFromContext(c)
		if !ok || apiKey == nil || apiKey.Group == nil || apiKey.Group.Platform != service.PlatformComposite {
			c.Next()
			return
		}
		if c.Request == nil || c.Request.Method == http.MethodGet || isStagedVideoFilesRoute(c.FullPath()) {
			c.Next()
			return
		}

		body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil {
			if middleware.RejectRequestBodyReadError(c, "middleware.composite_route", err) {
				return
			}
			middleware.AbortWithRequestBodyReadFailure(c, "middleware.composite_route", err)
			return
		}

		// Live 入口按 session.model 分发并改写（与白名单准入、Live handler 的
		// 解析保持一致），避免顶层 model 别名与 session 模型不一致时改错对象。
		routePath := c.FullPath()
		model := requestmodel.FromBodyForRoute(routePath, c.GetHeader("Content-Type"), body)
		if model != "" {
			decision, err := resolver.Resolve(c.Request.Context(), apiKey.Group.ID, model, compositeRouteEndpointForPath(c.Request.URL.Path))
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"type": "server_error", "message": "Failed to resolve composite model route"}})
				c.Abort()
				return
			}
			// 含 OAuth 账号的跨平台歧义是分组配置错误：拒绝而不是放行。否则未解析的
			// 请求落到默认 Anthropic handler，handler 再按模型名前缀另猜平台，
			// OAuth 凭据被送进不匹配的协议管线（如 ChatGPT token 发往 Anthropic）。
			if decision.OAuthAmbiguous() {
				service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalModelConfiguration)
				c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": gin.H{"type": "invalid_request_error", "message": decision.AmbiguousMessage()}})
				return
			}
			if !decision.Matched {
				if !compositeRouteResolutionRequired(c.Request.URL.Path) {
					// 非文本端点（Seedance 任务、媒体等）由 handler 按自身平台语义处理。
					requestmodel.ResetRequestBody(c.Request, body)
					c.Next()
					return
				}
				// 文本端点的模型既无显式路由、也无账号映射/候选池可归入具体平台：
				// 继续放行只会落到通用网关并按通用协议报错。对 composite 在入口明确
				// 以请求错误拒绝（带模型名与原因），信封按入站 endpoint 协议选择。
				writeCompositeRouteAdmissionError(c, http.StatusBadRequest, fmt.Sprintf("Model %q cannot be resolved to any platform in this composite group (%s)", model, decision.Reason))
				return
			}
			if isCompositePoolResponsesContinuation(c, decision, body) {
				// 续链绑定只由 OpenAI 网关链创建，归属账号必然属于 OpenAI 兼容族：候选池收窄到
				// 兼容族后由 OpenAI handler 按归属账号钉住与守卫，避免跨族池选到无该响应状态的
				// 账号（静默丢失上下文或跨租户续链）。
				decision.CandidatePlatforms = openAICompatibleCandidatePlatforms(decision.CandidatePlatforms)
				if len(decision.CandidatePlatforms) == 0 {
					writeCompositeRouteAdmissionError(c, http.StatusBadRequest, fmt.Sprintf("Model %q has no OpenAI-compatible account in this composite group to continue previous_response_id; resend the full conversation without previous_response_id", model))
					return
				}
			} else if isCompositePoolResponsesCompact(c, decision, body) {
				// /responses/compact（含裸 /responses 的 compaction_trigger v1/v2）仅由 OpenAI 网关链
				// 支持（含 compact 归一化、渠道限制与心跳）：跨族候选池收窄到 OpenAI 兼容族，
				// 避免落入通用网关按普通 Responses 误转协议。
				decision.CandidatePlatforms = openAICompatibleCandidatePlatforms(decision.CandidatePlatforms)
				if len(decision.CandidatePlatforms) == 0 {
					writeCompositeRouteAdmissionError(c, http.StatusBadRequest, fmt.Sprintf("Model %q has no OpenAI-compatible account in this composite group to support /responses/compact", model))
					return
				}
			} else if isCompositePoolResponsesInputTokens(c, decision) {
				// /responses/input_tokens 为免计费 token 预检端点，仅由 OpenAI 网关链支持：
				// 跨族候选池收窄到 OpenAI 兼容族，防止落入通用网关触发真实推理并扣费。
				decision.CandidatePlatforms = openAICompatibleCandidatePlatforms(decision.CandidatePlatforms)
				if len(decision.CandidatePlatforms) == 0 {
					writeCompositeRouteAdmissionError(c, http.StatusBadRequest, fmt.Sprintf("Model %q has no OpenAI-compatible account in this composite group to support /responses/input_tokens", model))
					return
				}
			} else if isVideoReadEnabled != nil && isCompositePoolResponsesVideoRead(c, decision, body) && isVideoReadEnabled(c.Request.Context(), apiKey) {
				// 服务端 video_read 桥接仅支持直连 OpenAI OAuth 账号：跨族候选池收窄到 openai，
				// 避免落入通用网关或其他不具备服务端视频抽帧能力的平台。
				decision.CandidatePlatforms = openAIOnlyCandidatePlatforms(decision.CandidatePlatforms)
				if len(decision.CandidatePlatforms) == 0 {
					writeCompositeRouteAdmissionError(c, http.StatusBadRequest, fmt.Sprintf("Model %q has no OpenAI account in this composite group to support video_read", model))
					return
				}
			}
			c.Request = c.Request.WithContext(service.WithCompositeRouteDecision(c.Request.Context(), decision))
			if upstreamModel := strings.TrimSpace(decision.UpstreamModel); upstreamModel != "" && upstreamModel != model && gjson.ValidBytes(body) {
				if _, modelPath := requestmodel.JSONModelPathForRoute(routePath, body); modelPath != "" {
					body = service.RewriteCompositeRequestModel(body, modelPath, upstreamModel)
				}
			}
		}
		requestmodel.ResetRequestBody(c.Request, body)
		c.Next()
	}
}

func isStagedVideoFilesRoute(fullPath string) bool {
	switch fullPath {
	case "/v1/files", "/files", "/v1/files/:file_id", "/files/:file_id":
		return true
	default:
		return false
	}
}

func compositeGeminiTargetPlatformMiddleware(resolver *service.CompositeRouteResolver) gin.HandlerFunc {
	if resolver == nil {
		resolver = service.NewCompositeRouteResolver(nil)
	}
	return func(c *gin.Context) {
		apiKey, ok := middleware.GetAPIKeyFromContext(c)
		if ok && apiKey != nil && apiKey.Group != nil && apiKey.Group.Platform == service.PlatformComposite {
			model := compositeGeminiModelFromParams(c)
			if model == "" && c.Request != nil && (c.Request.Method == http.MethodPost || c.Request.Method == http.MethodPut || c.Request.Method == http.MethodPatch) {
				body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
				if err != nil {
					if middleware.RejectRequestBodyReadError(c, "middleware.composite_gemini_route", err) {
						return
					}
					middleware.AbortWithRequestBodyReadFailure(c, "middleware.composite_gemini_route", err)
					return
				}
				requestmodel.ResetRequestBody(c.Request, body)
				model = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(requestmodel.FromBodyForRoute(c.FullPath(), c.GetHeader("Content-Type"), body)), "models/"))
			}
			if model != "" {
				decision, err := resolver.Resolve(c.Request.Context(), apiKey.Group.ID, model, service.CompositeRouteEndpointGemini)
				if err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"type": "server_error", "message": "Failed to resolve composite model route"}})
					c.Abort()
					return
				}
				if decision.Matched {
					if narrowed, ok := narrowCompositeDecisionForGeminiEndpoint(decision); ok {
						c.Request = c.Request.WithContext(service.WithCompositeRouteDecision(c.Request.Context(), narrowed))
					}
				}
			}
			if _, resolved := service.ResolvedTargetPlatformFromContext(c.Request.Context()); !resolved {
				c.Request = c.Request.WithContext(service.WithResolvedTargetPlatform(c.Request.Context(), service.PlatformGemini))
			}
		}
		c.Next()
	}
}

// narrowCompositeDecisionForGeminiEndpoint 约束 /v1beta/* 上的非显式路由归属决策：
// 显式路由与内置 detector 原样保留；账号映射/账号池仅保留可承接 Gemini v1beta 的平台
// （gemini / antigravity），避免外平台 "*" 通配把 /v1beta 钉死到不兼容平台报 400，
// 也使 ["antigravity", "openai"] 池收窄到 antigravity 单目标继续服务。
func narrowCompositeDecisionForGeminiEndpoint(decision service.CompositeRouteDecision) (service.CompositeRouteDecision, bool) {
	if decision.Source != service.CompositeRouteSourceAccount && decision.Source != service.CompositeRouteSourceAccountPool {
		return decision, true
	}
	isGeminiCapable := func(platform string) bool {
		return platform == service.PlatformGemini || platform == service.PlatformAntigravity
	}
	if target := strings.TrimSpace(decision.TargetPlatform); target != "" {
		if !isGeminiCapable(target) {
			return service.CompositeRouteDecision{}, false
		}
		return decision, true
	}
	narrowed := make([]string, 0, len(decision.CandidatePlatforms))
	for _, p := range decision.CandidatePlatforms {
		if isGeminiCapable(p) {
			narrowed = append(narrowed, p)
		}
	}
	if len(narrowed) == 0 {
		return service.CompositeRouteDecision{}, false
	}
	decision.Source = service.CompositeRouteSourceAccount
	if len(narrowed) == 1 {
		decision.TargetPlatform = narrowed[0]
	} else {
		decision.TargetPlatform = service.PlatformGemini
	}
	decision.CandidatePlatforms = nil
	if strings.TrimSpace(decision.UpstreamModel) == "" {
		decision.UpstreamModel = decision.PublicModel
	}
	return decision, true
}

// grokCustomVoiceEndpoint derives the upstream Voice endpoint for the
// /custom-voices/:voice_id[/audio] routes.
//
// The /audio suffix must be decided from the matched route template, not from
// the raw URL path: a voice literally named "audio" makes GET
// /custom-voices/audio match /custom-voices/:voice_id, and a raw-path suffix
// check would rewrite it to custom-voices/audio/audio — turning a profile
// lookup into an audio download.
func grokCustomVoiceEndpoint(c *gin.Context) string {
	endpoint := "custom-voices/" + c.Param("voice_id")
	if strings.HasSuffix(c.FullPath(), "/:voice_id/audio") {
		endpoint += "/audio"
	}
	return endpoint
}

func compositeGeminiModelFromParams(c *gin.Context) string {
	if c == nil {
		return ""
	}
	if model := strings.TrimSpace(c.Param("model")); model != "" {
		return model
	}
	modelAction := strings.TrimPrefix(strings.TrimSpace(c.Param("modelAction")), "/")
	if modelAction == "" {
		return ""
	}
	if idx := strings.LastIndex(modelAction, ":"); idx >= 0 {
		return strings.TrimSpace(modelAction[:idx])
	}
	return modelAction
}

// isCompositePoolResponsesContinuation 报告请求是否为 composite 账号池上的 Responses
// 续链（带 previous_response_id）。
func isCompositePoolResponsesContinuation(c *gin.Context, decision service.CompositeRouteDecision, body []byte) bool {
	if c == nil || c.Request == nil || c.Request.URL == nil || !strings.Contains(c.Request.URL.Path, "/responses") {
		return false
	}
	if strings.TrimSpace(decision.TargetPlatform) != "" || len(decision.CandidatePlatforms) == 0 {
		return false
	}
	return strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) != ""
}

func isCompositePoolResponsesCompact(c *gin.Context, decision service.CompositeRouteDecision, body []byte) bool {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return false
	}
	if strings.TrimSpace(decision.TargetPlatform) != "" || len(decision.CandidatePlatforms) == 0 {
		return false
	}
	path := strings.TrimRight(c.Request.URL.Path, "/")
	if strings.HasSuffix(path, "/responses/compact") {
		return true
	}
	if path == "/v1/responses" || path == "/responses" || path == "/backend-api/codex/responses" {
		return service.HasCompactionTriggerInInput(body)
	}
	return false
}

func isCompositePoolResponsesInputTokens(c *gin.Context, decision service.CompositeRouteDecision) bool {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return false
	}
	if strings.TrimSpace(decision.TargetPlatform) != "" || len(decision.CandidatePlatforms) == 0 {
		return false
	}
	return service.IsOpenAIResponsesInputTokensRequestPath(c)
}

func isCompositePoolResponsesVideoRead(c *gin.Context, decision service.CompositeRouteDecision, body []byte) bool {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return false
	}
	if strings.TrimSpace(decision.TargetPlatform) != "" || len(decision.CandidatePlatforms) == 0 {
		return false
	}
	path := strings.TrimRight(c.Request.URL.Path, "/")
	if path != "/v1/responses" && path != "/responses" && path != "/backend-api/codex/responses" {
		return false
	}
	if !openaivideo.MayContainVideoReference(body) {
		return false
	}
	_, matched, _ := openaivideo.Reference(body)
	return matched
}

func openAIOnlyCandidatePlatforms(candidates []string) []string {
	out := make([]string, 0, 1)
	for _, platform := range candidates {
		if platform == service.PlatformOpenAI {
			out = append(out, platform)
		}
	}
	return out
}

// openAICompatibleCandidatePlatforms 返回候选平台中经 OpenAI 网关转发的平台（保持顺序）。
func openAICompatibleCandidatePlatforms(candidates []string) []string {
	out := make([]string, 0, len(candidates))
	for _, platform := range candidates {
		if isOpenAICompatibleGatewayFamilyPlatform(platform) {
			out = append(out, platform)
		}
	}
	return out
}

// compositeRouteResolutionRequired 报告 composite 未解析的模型是否必须在入口拒绝：
// 文本端点放行后会被 handler 的 detector 折叠成单平台或落到通用网关错发协议。
func compositeRouteResolutionRequired(path string) bool {
	return strings.Contains(path, "/messages") ||
		strings.Contains(path, "/responses") ||
		strings.Contains(path, "/chat/completions")
}

func compositeRouteEndpointForPath(path string) string {
	switch {
	case strings.Contains(path, "/messages/count_tokens"):
		return service.CompositeRouteEndpointCountTokens
	case strings.Contains(path, "/messages"):
		return service.CompositeRouteEndpointMessages
	case strings.Contains(path, "/responses"),
		strings.Contains(path, "/alpha/search"),
		strings.Contains(path, "/realtime/calls"),
		strings.HasSuffix(strings.TrimRight(path, "/"), "/live"):
		return service.CompositeRouteEndpointResponses
	case strings.Contains(path, "/chat/completions"):
		return service.CompositeRouteEndpointChatCompletions
	case strings.Contains(path, "/embeddings"):
		return service.CompositeRouteEndpointEmbeddings
	case strings.Contains(path, "/images/"):
		return service.CompositeRouteEndpointImages
	case strings.Contains(path, "/v1beta/"):
		return service.CompositeRouteEndpointGemini
	default:
		return service.CompositeRouteEndpointAny
	}
}
