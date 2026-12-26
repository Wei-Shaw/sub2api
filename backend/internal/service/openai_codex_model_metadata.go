package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

var codexToolCapabilityFields = []string{
	"service_tiers",
	"supports_search_tool", "apply_patch_tool_type", "comp_hash", "tool_mode", "use_responses_lite",
	"multi_agent_reasoning_effort", "multi_agent_version",
}

func applyCodexToolCapabilities(dst, src map[string]json.RawMessage, overwrite bool) bool {
	changed := false
	for _, field := range codexToolCapabilityFields {
		value := bytes.TrimSpace(src[field])
		if len(value) == 0 {
			continue
		}
		if field == "service_tiers" && bytes.Equal(value, []byte("null")) {
			value = []byte("[]")
		}
		// These Codex fields are nullable booleans or strings, never arbitrary objects.
		if !bytes.Equal(value, []byte("null")) {
			if field == "service_tiers" {
				var tiers []configuredCodexServiceTier
				if json.Unmarshal(value, &tiers) != nil {
					continue
				}
			} else if field == "supports_search_tool" || field == "use_responses_lite" {
				if !bytes.Equal(value, []byte("true")) && !bytes.Equal(value, []byte("false")) {
					continue
				}
			} else {
				var text string
				if json.Unmarshal(value, &text) != nil {
					continue
				}
			}
		}
		current, exists := dst[field]
		if (exists && !overwrite) || bytes.Equal(current, value) {
			continue
		}
		dst[field] = append(json.RawMessage(nil), value...)
		changed = true
	}
	return changed
}

// On ChatGPT subscriptions, Pro 200 includes GPT-6.2 Sol Ultrafast and
// Pro 500 includes both GPT-6.2 models. Workspace grants come from discovery.
func gpt62PlanIncludesUltrafast(account *Account, base string) bool {
	if !account.IsOpenAIOAuthLike() || (base != "gpt-6.2-sol" && base != "gpt-6.2-astra") {
		return false
	}
	// Use the same subscription SKU aliases as the account plan picker.
	plan := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '-', '_':
			return -1
		}
		return r
	}, strings.ToLower(strings.TrimSpace(account.GetCredential("plan_type"))))
	switch plan {
	case "pro", "chatgptpro":
		return base == "gpt-6.2-sol"
	case "promax":
		return true
	default:
		return false
	}
}

func accountCodexToolCapabilities(account *Account, modelID string) map[string]json.RawMessage {
	capabilities := make(map[string]json.RawMessage)
	if account == nil {
		return capabilities
	}
	if metadata, ok := account.GetUpstreamModelMetadata(modelID); ok {
		applyCodexToolCapabilities(capabilities, metadata.CodexToolCapabilities, true)
	}
	if account.IsOpenAI() && shouldForwardOpenAIResponsesViaRawChatCompletions(account) {
		// This bridge implements client-side tool discovery, even without a native manifest.
		applyCodexToolCapabilities(capabilities, map[string]json.RawMessage{"supports_search_tool": json.RawMessage("true")}, false)
	}
	// Codex 0.153's bundled Astra catalog verifies these values. API-key routes
	// use standard Responses, not the ChatGPT-only Responses Lite wire.
	baseURL := strings.TrimSpace(account.GetCredential("base_url"))
	if baseURL == "" {
		baseURL = account.GetOpenAIBaseURL()
	}
	parsed, err := url.Parse(baseURL)
	official := err == nil && (strings.EqualFold(parsed.Hostname(), "api.openai.com") ||
		(account.IsOpenAIOAuth() && strings.EqualFold(parsed.Hostname(), "chatgpt.com")))
	if account.IsOpenAI() && (openai.GPT63ModelID(modelID) != "" || openai.GPT62ModelID(modelID) != "" || isOpenAIGPT6AstraModel(modelID) || openai.IsGPT61SolModelSpelling(modelID) || openai.IsGPT61TerraModelSpelling(modelID)) && official {
		defaults := map[string]json.RawMessage{
			"supports_search_tool":  json.RawMessage("true"),
			"apply_patch_tool_type": json.RawMessage(`"freeform"`),
			"comp_hash":             json.RawMessage(`"3000"`),
			"tool_mode":             json.RawMessage("null"),
			"use_responses_lite":    json.RawMessage("false"),
		}
		if account.IsOpenAIOAuth() {
			defaults["tool_mode"] = json.RawMessage(`"code_mode_only"`)
			defaults["use_responses_lite"] = json.RawMessage("true")
		}
		applyCodexToolCapabilities(capabilities, defaults, false)
	}
	if account.IsOpenAIApiKey() {
		target := modelID
		if isOpenAIGPT6AstraModel(target) {
			target = "gpt-6-astra"
		} else if base := openai.GPT63ModelID(target); base != "" {
			target = base
		}
		_, disabled := apiKeyCodexModelsWithoutResponsesLite[target]
		if disabled {
			capabilities["use_responses_lite"] = json.RawMessage("false")
		}
	}
	// Preserve declared tiers (including their provider-specific fields). An older
	// OAuth snapshot can list only Fast even for a newly entitled subscription.
	base := openai.GPT62ModelID(modelID)
	planIncludesUltra := gpt62PlanIncludesUltrafast(account, base)
	apiUltra := account.IsOpenAIApiKey() && isOfficialOpenAIModelsBaseURL(baseURL) && (base != "" || isOpenAIGPT6AstraModel(modelID))
	tiers := capabilities["service_tiers"]
	if (apiUltra && len(tiers) == 0) || (planIncludesUltra && !gjson.GetBytes(tiers, `#(id=="ultrafast")`).Exists()) {
		if len(tiers) == 0 {
			tiers, err = json.Marshal(configuredCodexServiceTiersForModel(modelID))
			if err != nil {
				panic(err)
			}
		}
		description := "Lowest latency; increased subscription usage."
		if apiUltra {
			description = fmt.Sprintf("Lowest latency; %gx Standard token pricing.", openAIUltrafastMultiplier(modelID, time.Now()))
		}
		tiers, err = sjson.SetBytes(tiers, "-1", configuredCodexServiceTier{ID: OpenAIFastTierUltrafast, Name: "Ultrafast", Description: description})
		if err != nil {
			panic(err)
		}
		capabilities["service_tiers"] = tiers
	}
	return capabilities
}

// codexModelRoutingAccountIDs 返回分组显式为该公开别名声明的账号集合。
//
// 返回非空表示运营者已经用 model_routing 指明“这个别名由这些账号服务”，此时别名的
// 归属不再是需要推断的未知量：能力声明只看这些账号，且不再因为它们映射到不同上游而
// 判定为冲突。返回空表示没有相关规则，保持原有的全量推断与失败即关闭行为。
func codexModelRoutingAccountIDs(group *Group, modelID string) []int64 {
	if group == nil {
		return nil
	}
	return group.GetRoutingAccountIDs(strings.TrimSpace(modelID))
}

func codexAccountServesPlatformModel(account *Account, platform, modelID string) bool {
	return account.Platform == platform ||
		(account.Platform == PlatformAntigravity && mixedListingAccountAllowed(platform, account) &&
			mixedListingModelAllowed(platform, modelID))
}

func groupCodexModelMetadata(
	platform string,
	modelID string,
	accounts []Account,
	group *Group,
	compositeRoutes []CompositeModelRoute,
	compositeRoutesAvailable bool,
) (codexModelMetadataOverride, bool) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return codexModelMetadataOverride{}, false
	}
	// 显式路由规则本身与平台无关，先取出来供后续两处判定共用。
	routedAccountIDs := codexModelRoutingAccountIDs(group, modelID)
	routed := len(routedAccountIDs) > 0
	upstreamModel := modelID
	if platform == PlatformComposite {
		var resolved bool
		platform, upstreamModel, resolved = resolveCodexCompositeModelTarget(
			modelID,
			accounts,
			compositeRoutes,
			compositeRoutesAvailable,
		)
		if !resolved {
			if !routed && codexExplicitModelTargetsConflict(accounts, modelID) {
				return codexModelMetadataOverride{
					reasoningConflict:       true,
					inputModalitiesConflict: true,
				}, true
			}
			return codexModelMetadataOverride{}, false
		}
	}
	if !isConcreteRequestPlatform(platform) {
		return codexModelMetadataOverride{}, false
	}

	explicitClaims := false
	if upstreamModel == modelID {
		for i := range accounts {
			account := &accounts[i]
			if routed && !containsInt64(routedAccountIDs, account.ID) {
				continue
			}
			if codexAccountServesPlatformModel(account, platform, modelID) && codexExplicitModelMappingClaims(*account, modelID) {
				explicitClaims = true
				break
			}
		}
	}
	// 别名已被显式路由声明时，"多个账号映射到不同上游"是故障转移的正常写法，不是歧义，
	// 因此不再失败即关闭；能力回落到与单账号无快照时相同的按名推导。
	explicitTargetsConflict := explicitClaims && !routed &&
		codexExplicitModelTargetsConflictForPlatform(accounts, platform, modelID)
	publicAlias := upstreamModel != modelID
	candidates := make([]UpstreamModelMetadata, 0)
	missingMetadata := false
	audioInput := true
	for i := range accounts {
		account := &accounts[i]
		if !codexAccountServesPlatformModel(account, platform, modelID) {
			continue
		}
		if routed && !containsInt64(routedAccountIDs, account.ID) {
			continue
		}
		var lookupModel string
		if explicitClaims {
			if !codexExplicitModelMappingClaims(*account, modelID) {
				continue
			}
			lookupModel = account.GetMappedModel(modelID)
		} else {
			if !account.IsModelSupported(upstreamModel) {
				continue
			}
			lookupModel = account.GetMappedModel(upstreamModel)
		}
		if strings.TrimSpace(lookupModel) != modelID {
			publicAlias = true
		}
		metadata, ok := account.GetUpstreamModelMetadata(lookupModel)
		audioInput = audioInput && accountCodexModelSupportsAudioInput(account, lookupModel, metadata.InputModalities)
		if !ok {
			if explicitTargetsConflict {
				return codexModelMetadataOverride{
					reasoningConflict:       true,
					inputModalitiesConflict: true,
				}, true
			}
			missingMetadata = true
		}
		metadata.CodexToolCapabilities = accountCodexToolCapabilities(account, lookupModel)
		candidates = append(candidates, metadata)
	}
	if len(candidates) == 0 {
		return codexModelMetadataOverride{}, false
	}
	metadata := intersectUpstreamModelMetadata(modelID, candidates)
	if missingMetadata {
		metadata = codexModelMetadataOverride{UpstreamModelMetadata: UpstreamModelMetadata{
			CodexToolCapabilities: metadata.CodexToolCapabilities,
		}}
	}
	if publicAlias {
		metadata.DisplayName = modelID
		metadata.Description = configuredCodexCustomDescription
	}
	metadata.audioInput = audioInput
	return metadata, true
}

func accountCodexModelSupportsAudioInput(account *Account, modelID string, modalities []string) bool {
	if account == nil || !account.IsOpenAI() {
		return false
	}
	if resolveUpstreamProtocol(account, APIProtocolResponses, modelID, nil) != APIProtocolResponses {
		return false
	}
	if len(modalities) > 0 {
		return stringSliceContains(modalities, "audio")
	}
	// Bundled Codex subscription manifests declare audio for GPT-6.2 Sol
	// (subscription-only) and GPT-6.3 Astra. Official OpenAI Responses API also
	// supports native audio input for GPT-6.3 Astra.
	if openai.GPT63ModelID(modelID) == "gpt-6.3-astra" {
		if account.IsOpenAIOAuthLike() {
			return true
		}
		baseURL := strings.TrimSpace(account.GetCredential("base_url"))
		if baseURL == "" {
			baseURL = account.GetOpenAIBaseURL()
		}
		return account.IsOpenAIApiKey() && isOfficialOpenAIModelsBaseURL(baseURL)
	}
	return account.IsOpenAIOAuthLike() && openai.GPT62ModelID(modelID) == "gpt-6.2-sol"
}

func codexExplicitModelTargetsConflict(accounts []Account, modelID string) bool {
	targets := make(map[string]struct{})
	for i := range accounts {
		account := &accounts[i]
		mappedModel, matched := account.ResolveMappedModel(modelID)
		mappedModel = strings.TrimSpace(mappedModel)
		if !matched || mappedModel == "" {
			continue
		}
		targets[strings.TrimSpace(account.Platform)+"\x00"+mappedModel] = struct{}{}
	}
	return len(targets) > 1
}

func codexExplicitModelTargetsConflictForPlatform(accounts []Account, platform, modelID string) bool {
	targets := make(map[string]struct{})
	for i := range accounts {
		account := &accounts[i]
		if !codexAccountServesPlatformModel(account, platform, modelID) {
			continue
		}
		mappedModel, matched := account.ResolveMappedModel(modelID)
		mappedModel = strings.TrimSpace(mappedModel)
		if !matched || mappedModel == "" {
			continue
		}
		targets[mappedModel] = struct{}{}
	}
	return len(targets) > 1
}

// intersectCodexServiceTiers 按 tier ID 取所有候选账号共有的档位，
// 保留首个候选中的档位对象与顺序；任一候选的档位无法解析时返回 false。
func intersectCodexServiceTiers(candidates []UpstreamModelMetadata) (json.RawMessage, bool) {
	parse := func(raw json.RawMessage) ([]json.RawMessage, map[string]struct{}, bool) {
		var items []json.RawMessage
		if json.Unmarshal(bytes.TrimSpace(raw), &items) != nil {
			return nil, nil, false
		}
		ids := make(map[string]struct{}, len(items))
		for _, item := range items {
			var tier struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(item, &tier) != nil || strings.TrimSpace(tier.ID) == "" {
				return nil, nil, false
			}
			ids[strings.TrimSpace(tier.ID)] = struct{}{}
		}
		return items, ids, true
	}

	firstItems, sharedIDs, ok := parse(candidates[0].CodexToolCapabilities["service_tiers"])
	if !ok {
		return nil, false
	}
	for _, candidate := range candidates[1:] {
		_, ids, ok := parse(candidate.CodexToolCapabilities["service_tiers"])
		if !ok {
			return nil, false
		}
		for id := range sharedIDs {
			if _, exists := ids[id]; !exists {
				delete(sharedIDs, id)
			}
		}
	}
	shared := make([]json.RawMessage, 0, len(sharedIDs))
	for _, item := range firstItems {
		var tier struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(item, &tier) != nil {
			continue
		}
		if _, exists := sharedIDs[strings.TrimSpace(tier.ID)]; exists {
			shared = append(shared, item)
		}
	}
	encoded, err := json.Marshal(shared)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func intersectUpstreamModelMetadata(modelID string, candidates []UpstreamModelMetadata) codexModelMetadataOverride {
	result := codexModelMetadataOverride{UpstreamModelMetadata: UpstreamModelMetadata{ID: strings.TrimSpace(modelID)}}
	result.CodexToolCapabilities = make(map[string]json.RawMessage)
	for _, field := range codexToolCapabilityFields {
		if field == "service_tiers" {
			// Tiers are objects, not scalars: intersect them by tier id so a
			// mixed group keeps the tiers every account declares instead of
			// discarding the whole list when one account lacks ultrafast.
			if tiers, declared := intersectCodexServiceTiers(candidates); declared {
				result.CodexToolCapabilities[field] = tiers
			}
			continue
		}
		value := bytes.TrimSpace(candidates[0].CodexToolCapabilities[field])
		shared := len(value) > 0
		declared := shared
		for _, candidate := range candidates[1:] {
			declared = declared || len(candidate.CodexToolCapabilities[field]) > 0
			if !bytes.Equal(value, bytes.TrimSpace(candidate.CodexToolCapabilities[field])) {
				shared = false
			}
		}
		if field == "service_tiers" && !shared {
			if tiers, ok := intersectCodexServiceTiers(candidates); ok {
				result.CodexToolCapabilities[field] = tiers
				continue
			}
		}
		if shared {
			result.CodexToolCapabilities[field] = value
		} else if declared {
			fallback := json.RawMessage("null")
			switch field {
			case "supports_search_tool", "use_responses_lite":
				fallback = json.RawMessage("false")
			}
			result.CodexToolCapabilities[field] = fallback
		}
	}
	for _, candidate := range candidates {
		if result.DisplayName == "" && strings.TrimSpace(candidate.DisplayName) != "" {
			result.DisplayName = strings.TrimSpace(candidate.DisplayName)
		}
		if result.Description == "" && strings.TrimSpace(candidate.Description) != "" {
			result.Description = strings.TrimSpace(candidate.Description)
		}
	}

	reasoningKnown := true
	reasoningValue := false
	for i, candidate := range candidates {
		if candidate.Reasoning == nil {
			reasoningKnown = false
			break
		}
		if i == 0 {
			reasoningValue = *candidate.Reasoning
			continue
		}
		if reasoningValue != *candidate.Reasoning {
			reasoningKnown = false
			result.reasoningConflict = true
			break
		}
	}
	if reasoningKnown {
		result.Reasoning = &reasoningValue
		if reasoningValue {
			levels := normalizeReasoningLevels(candidates[0].SupportedReasoningLevels)
			for _, candidate := range candidates[1:] {
				levels = intersectOrderedStrings(levels, normalizeReasoningLevels(candidate.SupportedReasoningLevels))
			}
			result.SupportedReasoningLevels = levels
			if len(levels) == 0 {
				result.reasoningConflict = true
			} else {
				sharedDefault := normalizeReasoningLevel(candidates[0].DefaultReasoningLevel)
				for _, candidate := range candidates[1:] {
					if normalizeReasoningLevel(candidate.DefaultReasoningLevel) != sharedDefault {
						sharedDefault = ""
						break
					}
				}
				if !stringSliceContains(levels, sharedDefault) {
					sharedDefault = levels[0]
				}
				result.DefaultReasoningLevel = sharedDefault
			}
		}
	}

	modalitiesKnown := true
	modalities := normalizeCodexInputModalities(candidates[0].InputModalities)
	if len(modalities) == 0 {
		modalitiesKnown = false
	}
	for _, candidate := range candidates[1:] {
		candidateModalities := normalizeCodexInputModalities(candidate.InputModalities)
		if len(candidateModalities) == 0 {
			modalitiesKnown = false
			break
		}
		modalities = intersectOrderedStrings(modalities, candidateModalities)
	}
	if modalitiesKnown && len(modalities) > 0 {
		result.InputModalities = modalities
	} else if modalitiesKnown {
		result.inputModalitiesConflict = true
	}

	contextKnown := true
	for i, candidate := range candidates {
		if candidate.ContextWindow <= 0 {
			contextKnown = false
			break
		}
		if i == 0 || candidate.ContextWindow < result.ContextWindow {
			result.ContextWindow = candidate.ContextWindow
		}
	}
	if !contextKnown {
		result.ContextWindow = 0
	}
	for i, candidate := range candidates {
		maxContextWindow := candidate.MaxContextWindow
		if maxContextWindow <= 0 {
			// Older snapshots only stored the default window. Keep that bound
			// until a sync supplies the upstream's explicit maximum.
			maxContextWindow = candidate.ContextWindow
		}
		if maxContextWindow <= 0 {
			result.MaxContextWindow = 0
			break
		}
		if i == 0 || maxContextWindow < result.MaxContextWindow {
			result.MaxContextWindow = maxContextWindow
		}
	}
	return result
}

// intersectCodexServiceTiers keeps the service tiers every candidate declares.
//
// The Codex model catalog advertises a tier only when all accounts that can
// serve the model support it. Service tiers are objects ({id,name,description}),
// so comparing the whole JSON array would drop a shared tier such as "priority"
// in a mixed group where only some accounts also declare "ultrafast". Identical
// lists keep their raw bytes; otherwise tiers are matched by id, preserving the
// first candidate's order and object. An account without a parseable list
// declares no tiers, which keeps the "only tiers every account supports"
// contract.
func intersectCodexServiceTiers(candidates []UpstreamModelMetadata) (json.RawMessage, bool) {
	if len(candidates) == 0 {
		return nil, false
	}
	rawLists := make([][]byte, len(candidates))
	declared := false
	for i, candidate := range candidates {
		rawLists[i] = bytes.TrimSpace(candidate.CodexToolCapabilities["service_tiers"])
		if len(rawLists[i]) > 0 {
			declared = true
		}
	}
	if !declared {
		return nil, false
	}
	identical := true
	for _, value := range rawLists[1:] {
		if !bytes.Equal(rawLists[0], value) {
			identical = false
			break
		}
	}
	if identical {
		return append(json.RawMessage(nil), rawLists[0]...), true
	}

	tierIDs := make([]map[string]struct{}, len(candidates))
	parsedLists := make([][]json.RawMessage, len(candidates))
	for i, value := range rawLists {
		if len(value) == 0 || bytes.Equal(value, []byte("null")) {
			continue
		}
		parsed := gjson.ParseBytes(value)
		if !parsed.IsArray() {
			return json.RawMessage("[]"), true
		}
		tiers := parsed.Array()
		parsedLists[i] = make([]json.RawMessage, 0, len(tiers))
		tierIDs[i] = make(map[string]struct{}, len(tiers))
		for _, tier := range tiers {
			id := strings.TrimSpace(tier.Get("id").String())
			if id == "" {
				// A tier without an id cannot be matched across accounts.
				continue
			}
			parsedLists[i] = append(parsedLists[i], json.RawMessage(tier.Raw))
			tierIDs[i][id] = struct{}{}
		}
	}

	shared := make([]json.RawMessage, 0, len(parsedLists[0]))
	seen := make(map[string]struct{}, len(parsedLists[0]))
	for _, tier := range parsedLists[0] {
		id := strings.TrimSpace(gjson.GetBytes(tier, "id").String())
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		everyoneDeclares := true
		for _, ids := range tierIDs[1:] {
			if _, ok := ids[id]; !ok {
				everyoneDeclares = false
				break
			}
		}
		if !everyoneDeclares {
			continue
		}
		seen[id] = struct{}{}
		shared = append(shared, tier)
	}
	if len(shared) == 0 {
		return json.RawMessage("[]"), true
	}
	encoded, err := json.Marshal(shared)
	if err != nil {
		return json.RawMessage("[]"), true
	}
	return encoded, true
}

func applyUpstreamModelMetadataToCodexDescriptor(
	descriptor *configuredCodexModelDescriptor,
	metadata codexModelMetadataOverride,
) {
	if descriptor == nil {
		return
	}
	if strings.TrimSpace(metadata.DisplayName) != "" {
		descriptor.DisplayName = strings.TrimSpace(metadata.DisplayName)
	}
	if strings.TrimSpace(metadata.Description) != "" {
		descriptor.Description = strings.TrimSpace(metadata.Description)
	}
	if metadata.reasoningConflict {
		descriptor.DefaultReasoningLevel = nil
		descriptor.SupportedReasoningLevels = []configuredCodexReasoningLevel{}
	} else if metadata.Reasoning != nil && !*metadata.Reasoning {
		none := "none"
		descriptor.DefaultReasoningLevel = &none
		descriptor.SupportedReasoningLevels = []configuredCodexReasoningLevel{{
			Effort:      "none",
			Description: configuredCodexReasoningLevelDescription("none"),
		}}
	} else if metadata.Reasoning != nil && *metadata.Reasoning {
		levels := normalizeReasoningLevels(metadata.SupportedReasoningLevels)
		if len(levels) == 0 {
			descriptor.DefaultReasoningLevel = nil
			descriptor.SupportedReasoningLevels = []configuredCodexReasoningLevel{}
		} else {
			defaultLevel := normalizeReasoningLevel(metadata.DefaultReasoningLevel)
			if !stringSliceContains(levels, defaultLevel) {
				defaultLevel = levels[0]
			}
			descriptor.DefaultReasoningLevel = &defaultLevel
			descriptor.SupportedReasoningLevels = make([]configuredCodexReasoningLevel, 0, len(levels))
			for _, level := range levels {
				descriptor.SupportedReasoningLevels = append(descriptor.SupportedReasoningLevels, configuredCodexReasoningLevel{
					Effort:      level,
					Description: configuredCodexReasoningLevelDescription(level),
				})
			}
		}
	}
	if metadata.inputModalitiesConflict {
		descriptor.InputModalities = []string{"text"}
	} else if modalities := normalizeCodexInputModalities(metadata.InputModalities); len(modalities) > 0 {
		descriptor.InputModalities = modalities
	}
	if metadata.ContextWindow > 0 {
		descriptor.ContextWindow = metadata.ContextWindow
		descriptor.MaxContextWindow = metadata.ContextWindow
	}
	if metadata.MaxContextWindow > 0 {
		descriptor.MaxContextWindow = metadata.MaxContextWindow
		descriptor.ContextWindow = min(descriptor.ContextWindow, metadata.MaxContextWindow)
	}
}

func configuredCodexReasoningLevelDescription(level string) string {
	switch level {
	case "none":
		return "Use the model's default behavior without configurable reasoning"
	case "minimal":
		return "Minimal reasoning for the fastest responses"
	case "low":
		return "Fast responses with lighter reasoning"
	case "medium":
		return "Balanced reasoning for most coding tasks"
	case "high":
		return "Greater reasoning depth for coding and agent tasks"
	case "xhigh":
		return "Extra-high reasoning depth for difficult tasks"
	case "max":
		return "Maximum reasoning depth for complex tasks"
	case "ultra":
		return "Maximum reasoning with automatic task delegation"
	case "persistent":
		return "Keep working on long-running tasks"
	default:
		return "Reasoning effort supported by the upstream model"
	}
}

func intersectOrderedStrings(left, right []string) []string {
	rightSet := make(map[string]struct{}, len(right))
	for _, value := range right {
		rightSet[value] = struct{}{}
	}
	intersection := make([]string, 0, len(left))
	for _, value := range left {
		if _, ok := rightSet[value]; ok {
			intersection = append(intersection, value)
		}
	}
	return intersection
}

func stringSliceContains(values []string, target string) bool {
	if target == "" {
		return false
	}
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
