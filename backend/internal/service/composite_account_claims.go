package service

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

type cachedGrokNativeMapping struct {
	defaultText string
	mapping     map[string]string
}

var grokCompositeNativeMappingCache atomic.Value

func grokNativeDefaultModelMapping() map[string]string {
	opts := xai.RuntimeModelMappingOptions()
	opts.EnableCrossClientMap = false
	if cached, ok := grokCompositeNativeMappingCache.Load().(cachedGrokNativeMapping); ok && cached.defaultText == opts.DefaultText {
		return cached.mapping
	}
	built := xai.ModelMappingWithOptions(opts)
	grokCompositeNativeMappingCache.Store(cachedGrokNativeMapping{
		defaultText: opts.DefaultText,
		mapping:     built,
	})
	return built
}

// CompositeClaimStrength 表达账号对某模型的声明强度。ownership 据此分层：
// 存在强声明平台时池/单平台仅由强声明平台构成，完全无强声明才回退通配命中
// 平台集合，避免 catch-all 通配账号与显式声明平台混池（如 grok 精确别名被
// openai 的 "*" 通配冒领改写模型）。
type CompositeClaimStrength int

const (
	// CompositeClaimNone 无声明。
	CompositeClaimNone CompositeClaimStrength = iota
	// CompositeClaimWildcard 弱声明：model_mapping 通配命中（fallback 语义，
	// 仅在无任何强声明平台时参与池/单平台判定）。
	CompositeClaimWildcard
	// CompositeClaimExplicit 强声明：mapping 精确键命中（含平台既有归一化后的
	// 精确键），或受控 native（空 mapping 且 detector 平台一致且 IsModelSupported
	// 通过）。精确与受控 native 同为强等级。
	CompositeClaimExplicit
)

// CompositeAccountClaimStrength 返回 account 在「配置态」对 model 的声明强度。
// 只依赖持久化配置（mapping / 平台 / 目录），不读取限流等瞬态运行状态。
func CompositeAccountClaimStrength(account *Account, model string) CompositeClaimStrength {
	if account == nil {
		return CompositeClaimNone
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return CompositeClaimNone
	}

	mapping := account.GetModelMapping()
	if account.IsOpenAIPassthroughEnabled() && !account.IsOpenAIPassthroughModelFilterEnabled() {
		// 未开启按模型筛选的 OpenAI 透传账号忽略残留旧 model_mapping（#4936）：
		// 按空 mapping 进入下方受控 native 规则——对 OpenAI 原生模型（IsModelSupported 通过）
		// 给强声明，避免同组存在空映射号时被 account_model_not_owned 误踢；对非原生模型或
		// 自定义别名不声明（CompositeClaimNone），不冒领其它平台或未知别名。
		mapping = nil
	} else if account.Platform == PlatformAntigravity {
		// antigravity 只有管理员在账号上显式配置的映射构成 composite 声明。平台默认映射
		// （Claude / Gemini 模型）属于混合调度语义：开启混合调度时由 detector 判出的
		// anthropic / gemini 单目标经混合调度展开服务这些模型（配额、渠道定价与分组模型
		// 路由仍按该平台），与 main 及非 composite 分组一致；若默认映射也算声明，
		// 「anthropic + 混合调度 antigravity」会被静默改成账号池，antigravity 按自身
		// 平台计配额，绕过 anthropic 配额。
		mapping = stringMappingFromRaw(account.Credentials["model_mapping"])
	} else if account.Platform == PlatformGrok {
		// grok 空 mapping 时保留原生 Grok 模型目录，但剔除全局 grok_cross_client_model_map_enabled
		// 默认开启所注入的跨客户端桥接通配（gpt-* / claude-* / codex-* / o1* / o3* / o4*）：
		// 避免空映射 grok 账号在 composite 组内劫持混合调度 Antigravity 或故障期 Claude/GPT 流量。
		// 管理员在账号 credentials.model_mapping 上显式配置的通配仍原样保留。
		if raw := stringMappingFromRaw(account.Credentials["model_mapping"]); len(raw) > 0 {
			mapping = raw
		} else {
			mapping = grokNativeDefaultModelMapping()
		}
	}
	if len(mapping) == 0 {
		if account.IsSystemOneCapable() {
			// System One 账号（TypeSafe / Ollama Cloud）空 mapping：extra.allowed_models
			// 是管理员逐名声明的出站白名单（DetectModelPlatform 刻意不识别 ollama，
			// 受控 native 永不成立）。清单精确命中（IsModelSupported 的运行时白名单）
			// 即强声明，与 /v1/models 列表同一语义；无清单时 Ollama Cloud 为 deny-all，
			// TypeSafe 只保留 jev-latest。
			if account.IsModelSupported(model) {
				return CompositeClaimExplicit
			}
			return CompositeClaimNone
		}
		// 规则B：空 mapping 仅受控 native 声明。OpenAI OAuth 空 mapping 仍受
		// isOpenAIOAuthServableModel 约束（IsModelSupported 内部处理）。
		if platform, ok := DetectModelPlatform(model); !ok || platform != account.Platform {
			return CompositeClaimNone
		}
		if account.IsModelSupported(model) {
			return CompositeClaimExplicit
		}
		return CompositeClaimNone
	}
	return compositeMappingClaimStrength(account, mapping, model)
}

// compositeMappingClaimStrength 按账号映射的实际命中路径分级，与
// ResolveMappedModel 的匹配顺序一致：原始模型精确 → 原始通配 → 归一化精确 →
// 归一化通配；命中即终止。映射目标为空的条目沿用既有 strict claim 语义：不构
// 成声明，也不回落通配（显式条目对通配具有遮蔽性，转发阶段同样走不到通配）。
func compositeMappingClaimStrength(account *Account, mapping map[string]string, model string) CompositeClaimStrength {
	// 快路径：原始 mapping 精确键命中即返回显式声明。等价性前提是 stringMappingFromRaw
	// 的原始 mapping 是 GetModelMapping 结果的子集（非空原始 mapping 逐键保留 string 值，
	// 平台默认映射只向并集追加条目且不产生空目标），故此处命中必然等价于下方首个精确
	// 分支返回的 Explicit，其余键走原有匹配顺序。
	if explicitModelMappingClaims(*account, model) {
		return CompositeClaimExplicit
	}
	if mapped, exists := mapping[model]; exists {
		return compositeClaimStrengthForTarget(mapped, true)
	}
	if mapped, matched := matchWildcardMappingResult(mapping, model); matched {
		return compositeClaimStrengthForTarget(mapped, false)
	}
	normalized := normalizeRequestedModelForLookup(account.Platform, model)
	if normalized != model {
		if mapped, exists := mapping[normalized]; exists {
			return compositeClaimStrengthForTarget(mapped, true)
		}
		if mapped, matched := matchWildcardMappingResult(mapping, normalized); matched {
			return compositeClaimStrengthForTarget(mapped, false)
		}
	}
	return CompositeClaimNone
}

func compositeClaimStrengthForTarget(mapped string, exact bool) CompositeClaimStrength {
	if strings.TrimSpace(mapped) == "" {
		return CompositeClaimNone
	}
	if exact {
		return CompositeClaimExplicit
	}
	return CompositeClaimWildcard
}

// CompositeAccountClaimsModel 报告 account 在「配置态」是否能提供 model，是
// composite 候选平台选择期与后续构建期共用的统一能力谓词（任意强度命中均为
// true：通配账号在其平台入池后仍可被 selector 选中，与转发阶段映射一致）。
//
// 规则（评审收敛版）：
//   - A. 有效 model_mapping 非空：精确 / 既有通配（最长优先，含平台既有归一化
//     回退）命中且映射目标非空才可 claim；未命中不 native fallback。
//     Grok / Antigravity / Gemini GoogleOne 的默认映射经 GetModelMapping 生效，
//     归入本规则，与转发阶段账号级映射保持一致。
//   - B. 有效 model_mapping 为空：仅当 DetectModelPlatform(model) 与账号平台
//     一致且既有 IsModelSupported 通过才可 claim。opencode_go 无 detector 分支，
//     空 mapping 永不入池，仅显式 mapping 命中可入池。
//
// 空 mapping 账号不得凭 IsModelSupported 的 allow-all 语义冒领其他平台的模型。
// ownership 的池构成按 CompositeAccountClaimStrength 分层：有强声明平台时仅强
// 声明平台入池，完全无强声明才使用通配命中平台集合。
func CompositeAccountClaimsModel(account *Account, model string) bool {
	return CompositeAccountClaimStrength(account, model) != CompositeClaimNone
}

// CompositeAccountMeetsClaimTier 是选号期的 composite 归属判定（account_model 否决与
// 账号池模型门共用）：账号对公开模型的声明强度须达到构成本次归属时采用的层级。存在
// 强声明平台时只有强声明账号可承接，通配 catch-all 账号不得冒领显式绑定的公开模型；
// ctx 无层级信息时任意强度均可（等价 CompositeAccountClaimsModel）。
func CompositeAccountMeetsClaimTier(ctx context.Context, account *Account, model string) bool {
	strength := CompositeAccountClaimStrength(account, model)
	if strength == CompositeClaimNone {
		return false
	}
	if ctx == nil {
		return true
	}
	required, ok := ctx.Value(ctxkey.CompositeRequiredClaimStrength).(CompositeClaimStrength)
	return !ok || strength >= required
}
