package service

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

func fpIdentity(a *Account) string {
	if id := strings.TrimSpace(a.GetChatGPTAccountID()); id != "" {
		return fmt.Sprintf("%x", sha256.Sum256([]byte("sub2api:numeric:v1:"+id)))
	}
	return ""
}

func fpAccount(ctx context.Context, a *Account, model string) error {
	if a == nil || !a.IsOpenAIOAuth() || a.IsShadow() || a.IsOpenAIAgentIdentity() || a.IsSyntheticUITest() || !a.IsActive() {
		return errors.New("仅支持有效的 OpenAI OAuth 主账号")
	}
	// Pinned manual checks may select an account excluded from normal scheduling.
	now := time.Now()
	if a.IsRateLimited() || a.GetModelRateLimitRemainingTimeWithContext(ctx, model) > 0 ||
		(a.TempUnschedulableUntil != nil && now.Before(*a.TempUnschedulableUntil)) ||
		(a.OverloadUntil != nil && now.Before(*a.OverloadUntil)) || (a.ExpiresAt != nil && !now.Before(*a.ExpiresAt)) {
		return errors.New("账号限流、冷却或已过期，未发送探针")
	}
	if a.ProxyID != nil && (a.Proxy == nil || !a.Proxy.IsActive() || a.Proxy.IsExpired(now) || a.Proxy.Host == "" || a.Proxy.Protocol == "" || a.Proxy.Port < 1) {
		return errors.New("原代理不可用，已阻止直连")
	}
	if !a.IsModelSupported(model) || a.GetOpenAIAccessToken() == "" {
		return errors.New("账号不支持当前模型或凭据不可用")
	}
	return nil
}

func (s *AccountTestService) fpSend(ctx context.Context, a *Account, r *FPResult) {
	r.State = "error"
	payload := createOpenAITestPayload(r.Sent, true)
	payload["input"] = []map[string]any{{"role": "user", "content": []map[string]string{{"type": "input_text", "text": FPPrompt}}}}
	payload["instructions"] = "Follow the user request."
	payload["reasoning"] = map[string]string{"effort": r.Effort}
	payload["tools"] = []string{}
	payload["tool_choice"] = "none"
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileOpenAI), "POST", chatgptCodexAPIURL, bytes.NewReader(body))
	if err != nil {
		r.Message = "请求构造失败"
		return
	}
	req.Host = "chatgpt.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+a.GetOpenAIAccessToken())
	applyOpenAICodexProbeHeaders(req.Header)
	setOpenAIChatGPTAccountHeaders(req.Header, a)
	enforceCodexIdentityHeadersWithUA(req.Header, a.GetOpenAIUserAgent())
	a.ApplyHeaderOverrides(req.Context(), req.Header)
	proxy := ""
	if a.ProxyID != nil {
		proxy = a.Proxy.URL()
	}
	resp, err := s.doOpenAIAccountTestUpstream(req, proxy, a, true)
	if err != nil {
		r.Message = "连接中断或超时，未重试"
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		r.Message = fmt.Sprintf("上游 HTTP %d，未重试", resp.StatusCode)
		if resp.StatusCode == 429 {
			r.State = "limited"
		}
		return
	}
	fpRead(resp.Body, r)
}

func fpRead(body io.Reader, r *FPResult) {
	r.State = "error"
	r.Message = "未收到完整响应，未重试"
	var obs upstreamResponseModelObserver
	var buf strings.Builder
	scan := bufio.NewScanner(io.LimitReader(body, 8<<20))
	scan.Buffer(make([]byte, 8192), 1<<20)
	for scan.Scan() {
		line := bytes.TrimSpace(scan.Bytes())
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		if !gjson.ValidBytes(data) {
			return
		}
		typ := gjson.GetBytes(data, "type").String()
		obs.ObserveOpenAI(data, typ)
		r.Reported = obs.Model()
		switch typ {
		case "response.failed", "error", "response.incomplete":
			return
		case "response.output_text.delta":
			_, _ = buf.WriteString(gjson.GetBytes(data, "delta").String())
			if buf.Len() > fpTextLimit {
				return
			}
		case "response.completed", "response.done":
			if gjson.GetBytes(data, "response.status").String() != "completed" {
				return
			}
			r.EffortReported = gjson.GetBytes(data, "response.reasoning.effort").String()
			r.Output = gjson.GetBytes(data, "response.usage.output_tokens").Int()
			r.Reasoning = gjson.GetBytes(data, "response.usage.output_tokens_details.reasoning_tokens").Int()
			r.State = "unknown"
			if obs.Conflict() || (r.Reported != "" && !upstreamModelsMatchForAudit(r.Sent, r.Reported)) {
				r.State = "conflict"
				r.Message = "上游声明不一致，请核对型号别名和路由"
				return
			}
			if r.Reported == "" || r.EffortReported != r.Effort {
				r.Message = "型号缺失或推理档位未确认"
				return
			}
			var final strings.Builder
			for _, item := range gjson.GetBytes(data, "response.output").Array() {
				if strings.HasSuffix(item.Get("type").String(), "_call") {
					r.Message = "含工具调用，未纳入"
					return
				}
				for _, part := range item.Get("content").Array() {
					if part.Get("type").String() == "output_text" {
						_, _ = final.WriteString(part.Get("text").String())
					}
				}
			}
			if final.Len() > fpTextLimit {
				r.Message = "输出超出安全长度限制"
				return
			}
			if buf.Len() == 0 {
				_, _ = buf.WriteString(final.String())
			} else if final.Len() > 0 && buf.String() != final.String() {
				r.Message = "流式文本与完成事件不一致"
				return
			}
			r.Sample.Numbers, r.Sample.Extra = fpParse(buf.String())
			if r.Sample.Numbers == nil {
				r.Message = "未收到可分析的输出文本"
				return
			}
			r.State = "collected"
			r.Message = "样本待审核，尚未入库"
			return
		}
	}
}
