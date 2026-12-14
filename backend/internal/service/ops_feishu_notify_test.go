package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// 这组测试盯的是「飞书群里到底会不会被吵到」。
//
// 三件事最容易做坏，所以每一件都有专门的用例：
//  1. 客户自己没余额 / 订阅到期，却往主人手机上推（线上 min_severity 是空串，级别过滤靠不住）；
//  2. 单条探针失败就发消息（一天几百条，群里没法看）；
//  3. 消息里又混进 upstream_error / P1 这种代码串（主人看不懂）。

// opsFeishuTestServer 是一个假的飞书群机器人：把收到的消息原文存下来，
// 测试就能断言「发了什么、发了几条」。真的发到飞书是做不到也不该做的。
type opsFeishuTestServer struct {
	server *httptest.Server

	mu       sync.Mutex
	messages []string
}

func newOpsFeishuTestServer(t *testing.T) *opsFeishuTestServer {
	t.Helper()
	fake := &opsFeishuTestServer{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Content struct {
				Text string "json:\"text\""
			} "json:\"content\""
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		fake.mu.Lock()
		fake.messages = append(fake.messages, payload.Content.Text)
		fake.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"code\":0,\"msg\":\"success\"}"))
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

// waitForCount 等消息攒到 want 条。发送走的是独立的 goroutine，断言前必须先等它到齐，
// 否则会变成「有时候过、有时候不过」的抖动测试。
func (f *opsFeishuTestServer) waitForCount(t *testing.T, want int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if f.count() >= want {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return f.snapshot()
}

// assertNoMessage 用一小段等待替代「立刻断言 0 条」：发送是异步的，
// 直接断言 0 条可能在消息还没发出来的时候就通过了，等于没测。
func (f *opsFeishuTestServer) assertNoMessage(t *testing.T) {
	t.Helper()
	time.Sleep(150 * time.Millisecond)
	if got := f.snapshot(); len(got) != 0 {
		t.Fatalf("不该推飞书，却收到 %d 条消息：%q", len(got), got)
	}
}

func (f *opsFeishuTestServer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.messages)
}

func (f *opsFeishuTestServer) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.messages...)
}

// newOpsFeishuTestNotifier 造一个直连假机器人的通知器。
// MinSeverity 故意留空 —— 线上就是空串，测试要跟线上同一个口径。
func newOpsFeishuTestNotifier(t *testing.T, webhookURL string) *opsFeishuNotifier {
	t.Helper()
	cfg := &OpsFeishuNotificationConfig{
		Enabled:               true,
		WebhookURL:            webhookURL,
		MinSeverity:           "",
		RateLimitPerHour:      100,
		BatchingWindowSeconds: 60,
	}
	notifier := newOpsFeishuNotifier(func(ctx context.Context) (*OpsFeishuNotificationConfig, error) {
		return cfg, nil
	})
	notifier.setConfig(cfg)
	return notifier
}

// opsFeishuTestEntry 造一条「请求错误」日志条目。
func opsFeishuTestEntry(modify func(entry *OpsInsertErrorLogInput)) *OpsInsertErrorLogInput {
	entry := &OpsInsertErrorLogInput{
		RequestID:  "req-test-1",
		Platform:   "openai",
		Model:      "gpt-5.6-terra",
		ErrorPhase: "internal",
		ErrorType:  "api_error",
		Severity:   "P1",
		StatusCode: 500,
		CreatedAt:  time.Date(2026, 11, 23, 21, 0, 0, 0, time.UTC),
	}
	if modify != nil {
		modify(entry)
	}
	return entry
}

// opsFeishuTestProbeEntry 造一条探针失败记录，字段口径与
// channel_monitor_error_log.go 的 buildChannelMonitorErrorEntry 保持一致。
func opsFeishuTestProbeEntry(platform, model string, at time.Time) *OpsInsertErrorLogInput {
	return &OpsInsertErrorLogInput{
		RequestID:       "probe-" + platform + "-" + model,
		Platform:        platform,
		Model:           model,
		RequestedModel:  model,
		InboundEndpoint: ChannelMonitorUsageInboundEndpoint,
		ErrorPhase:      "upstream",
		ErrorType:       opsFeishuProbeFailedErrorType,
		Severity:        "P2",
		ErrorMessage:    "context deadline exceeded",
		CreatedAt:       at,
	}
}

// opsFeishuTestProbeBatch 造一批探针失败记录：故意轮换 3 个平台 / 模型，
// 这样才能断言「汇总里说清了影响面」，而不是只报一个数字。
func opsFeishuTestProbeBatch(base time.Time, startIndex, count int) []*OpsInsertErrorLogInput {
	platforms := []string{"openai", "anthropic", "gemini"}
	entries := make([]*OpsInsertErrorLogInput, 0, count)
	for i := 0; i < count; i++ {
		index := startIndex + i
		entries = append(entries, opsFeishuTestProbeEntry(
			platforms[index%len(platforms)],
			fmt.Sprintf("model-%d", index%len(platforms)),
			base.Add(time.Duration(i)*time.Second),
		))
	}
	return entries
}

// TestFeishuBillingAndSubscriptionErrorsAreMuted 盯的是清单里两类错误一条都不许发。
// 它们是客户自己的问题（余额不足 / 订阅到期），不该吵主人。
func TestFeishuBillingAndSubscriptionErrorsAreMuted(t *testing.T) {
	for _, errType := range []string{"billing_error", "subscription_error"} {
		t.Run(errType, func(t *testing.T) {
			fake := newOpsFeishuTestServer(t)
			notifier := newOpsFeishuTestNotifier(t, fake.server.URL)

			entries := []*OpsInsertErrorLogInput{opsFeishuTestEntry(func(entry *OpsInsertErrorLogInput) {
				entry.ErrorType = errType
				entry.ErrorPhase = "request"
				entry.Severity = "P3"
				entry.StatusCode = 402
			})}

			notifier.enqueue(context.Background(), entries, time.Now())
			// 不推只影响飞书：条目本身照常落库（落库在 RecordErrorBatch 里做，不在本测试范围）。
			fake.assertNoMessage(t)
		})
	}
}

// TestFeishuSingleProbeFailureIsNotPushed 单条探针失败不打扰主人。
func TestFeishuSingleProbeFailureIsNotPushed(t *testing.T) {
	fake := newOpsFeishuTestServer(t)
	notifier := newOpsFeishuTestNotifier(t, fake.server.URL)

	notifier.enqueue(context.Background(), []*OpsInsertErrorLogInput{
		opsFeishuTestProbeEntry("openai", "gpt-5.6-terra", time.Now()),
	}, time.Now())

	fake.assertNoMessage(t)
}

// TestFeishuProbeStormSendsOneSummary 凑够门槛只发一条汇总，而不是一条失败一条消息。
func TestFeishuProbeStormSendsOneSummary(t *testing.T) {
	fake := newOpsFeishuTestServer(t)
	notifier := newOpsFeishuTestNotifier(t, fake.server.URL)

	base := time.Date(2026, 11, 23, 21, 0, 0, 0, time.UTC)
	entries := opsFeishuTestProbeBatch(base, 0, opsFeishuProbeStormMinFailures)

	notifier.enqueue(context.Background(), entries, base.Add(time.Minute))

	messages := fake.waitForCount(t, 1)
	if len(messages) != 1 {
		t.Fatalf("期望只发 1 条汇总，实际 %d 条：%q", len(messages), messages)
	}
	text := messages[0]
	if !strings.Contains(text, "上游") {
		t.Fatalf("汇总消息里应出现「上游」，实际：%q", text)
	}
	if !strings.Contains(text, fmt.Sprintf("%d 次", opsFeishuProbeStormMinFailures)) {
		t.Fatalf("汇总消息里应出现失败次数，实际：%q", text)
	}
	// 影响面也要写清：哪些平台、几个模型，不然主人还得回来问「是哪个渠道」。
	for _, want := range []string{"平台：", "模型：", "openai", "anthropic", "gemini"} {
		if !strings.Contains(text, want) {
			t.Fatalf("汇总消息里应出现 %q，实际：%q", want, text)
		}
	}
	assertFeishuTextHasNoCodeStrings(t, text)
	assertFeishuTextWithinLimit(t, text)
}

// TestFeishuProbeStormCooldownSuppressesRepeat 冷却期内再来一批，不再重复发。
func TestFeishuProbeStormCooldownSuppressesRepeat(t *testing.T) {
	notifier := newOpsFeishuNotifier(nil)
	base := time.Date(2026, 11, 23, 21, 0, 0, 0, time.UTC)

	// 第一批：正好凑够门槛，应该发。
	first := opsFeishuTestProbeBatch(base, 0, opsFeishuProbeStormMinFailures)
	if text := notifier.recordProbeFailuresLocked(first, base); text == "" {
		t.Fatal("第一批达到门槛，应该返回一条汇总文案")
	}

	// 第二批：还在 10 分钟冷却里，即使又攒够一批也不许再发。
	insideCooldown := base.Add(opsFeishuProbeStormCooldown - time.Minute)
	second := opsFeishuTestProbeBatch(insideCooldown, 0, opsFeishuProbeStormMinFailures)
	if text := notifier.recordProbeFailuresLocked(second, insideCooldown); text != "" {
		t.Fatalf("冷却期内不该再发汇总，却返回了：%q", text)
	}

	// 第三批：冷却过后还在失败，应该再报一条（否则主人以为已经好了）。
	afterCooldown := base.Add(opsFeishuProbeStormCooldown + time.Minute)
	text := notifier.recordProbeFailuresLocked(opsFeishuTestProbeBatch(afterCooldown, 0, 1), afterCooldown)
	if text == "" {
		t.Fatal("冷却结束且故障还在，应该再报一条")
	}
	if !strings.Contains(text, "上游") {
		t.Fatalf("汇总消息里应出现「上游」，实际：%q", text)
	}
	// 第三批只来 1 条，但窗口里还留着冷却期内那批的一部分，所以报出来的次数是
	// 「窗口内实际有多少条」—— 写「最近 5 分钟」就得跟这个数对得上。
	// 具体是 6 条：冷却期那批的第 3、4、5 条，加上第三批的 1 条，再加基准时刻的 2 条。
	if !strings.Contains(text, "6 次") {
		t.Fatalf("汇总消息里的次数应是窗口内的 6 次，实际：%q", text)
	}
	if strings.Contains(text, "11 次") {
		t.Fatalf("不该把已经滑出窗口的失败也算进来，实际：%q", text)
	}
	assertFeishuTextHasNoCodeStrings(t, text)
}

// TestFeishuProbeStormRecoveryNotice 报过风暴之后，安静一个窗口就补一条「已恢复」。
func TestFeishuProbeStormRecoveryNotice(t *testing.T) {
	notifier := newOpsFeishuNotifier(nil)
	base := time.Date(2026, 11, 23, 21, 0, 0, 0, time.UTC)

	failures := opsFeishuTestProbeBatch(base, 0, opsFeishuProbeStormMinFailures)
	if text := notifier.recordProbeFailuresLocked(failures, base); text == "" {
		t.Fatal("第一批达到门槛，应该返回一条汇总文案")
	}

	// 还不到一个窗口的安静时间：不发恢复。
	if text, _, ok := notifier.checkProbeStormRecovery(base.Add(opsFeishuProbeStormWindow - time.Second)); ok {
		t.Fatalf("安静时间不足一个窗口，不该发恢复消息，却发了：%q", text)
	}

	// 安静满一个窗口：发一条「上游已恢复」。
	recoveredAt := base.Add(opsFeishuProbeStormWindow + time.Second)
	text, _, ok := notifier.checkProbeStormRecovery(recoveredAt)
	if !ok {
		t.Fatal("连着一个窗口没有新失败，应该发一条恢复消息")
	}
	if !strings.Contains(text, "恢复") {
		t.Fatalf("恢复消息里应出现「恢复」，实际：%q", text)
	}
	assertFeishuTextHasNoCodeStrings(t, text)

	// 状态清掉了：不能再重复发第二条恢复。
	if _, _, ok := notifier.checkProbeStormRecovery(recoveredAt.Add(time.Hour)); ok {
		t.Fatal("恢复消息发过一次就该清状态，不该重复发")
	}
}

// TestFeishuTextHasNoCodeStrings 是最重要的一条：消息里不许再出现代码串。
// 挡住以后有人图省事，又把 error_type / 级别标签打回消息里。
func TestFeishuTextHasNoCodeStrings(t *testing.T) {
	cases := []struct {
		name   string
		entry  *OpsInsertErrorLogInput
		count  int
		expect string
	}{
		{
			name: "上游 5xx",
			entry: opsFeishuTestEntry(func(entry *OpsInsertErrorLogInput) {
				entry.ErrorPhase = "upstream"
				entry.ErrorType = "upstream_error"
				entry.Severity = "P1"
				entry.StatusCode = 503
				entry.UpstreamEndpoint = "https://api.example-upstream.com/v1/chat/completions"
				upstreamCode := 503
				entry.UpstreamStatusCode = &upstreamCode
			}),
			count:  3,
			expect: "上游返回 503",
		},
		{
			name:   "探针超时",
			entry:  opsFeishuTestProbeEntry("openai", "gpt-5.6-terra", time.Date(2026, 11, 23, 21, 0, 0, 0, time.UTC)),
			count:  1,
			expect: "上游探测超时",
		},
		{
			name: "没有可用账号",
			entry: opsFeishuTestEntry(func(entry *OpsInsertErrorLogInput) {
				entry.ErrorPhase = "routing"
				entry.ErrorType = "api_error"
				entry.Severity = "P1"
			}),
			count:  1,
			expect: "没有可用账号",
		},
		{
			name:   "平台内部出错",
			entry:  opsFeishuTestEntry(nil),
			count:  1,
			expect: "平台内部出错",
		},
		{
			name: "触发限流",
			entry: opsFeishuTestEntry(func(entry *OpsInsertErrorLogInput) {
				entry.ErrorPhase = "request"
				entry.ErrorType = "rate_limit_error"
				entry.Severity = "P1"
				entry.StatusCode = 429
			}),
			count:  1,
			expect: "触发限流",
		},
		{
			name: "客户密钥无效",
			entry: opsFeishuTestEntry(func(entry *OpsInsertErrorLogInput) {
				entry.ErrorPhase = "auth"
				entry.ErrorType = "authentication_error"
				entry.Severity = "P3"
				entry.StatusCode = 401
			}),
			count:  1,
			expect: "客户密钥无效",
		},
		{
			name: "没见过的错误类型走兜底",
			entry: opsFeishuTestEntry(func(entry *OpsInsertErrorLogInput) {
				entry.ErrorPhase = "网络层"
				entry.ErrorType = "某个将来才会有的类型"
				entry.Severity = "P2"
			}),
			count:  1,
			expect: "平台内部出现问题",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := buildFeishuErrorText(tc.entry, tc.count, tc.entry.CreatedAt)
			if !strings.Contains(text, tc.expect) {
				t.Fatalf("第一行原因应为 %q，实际：%q", tc.expect, text)
			}
			if !strings.HasPrefix(text, "【辰数告警】"+tc.expect) {
				t.Fatalf("原因短句必须出现在第一行，实际：%q", text)
			}
			assertFeishuTextHasNoCodeStrings(t, text)
			assertFeishuTextWithinLimit(t, text)
		})
	}
}

// TestFeishuTextKeepsUsefulFields 文案变短了，但能定位问题的信息不能丢。
func TestFeishuTextKeepsUsefulFields(t *testing.T) {
	entry := opsFeishuTestEntry(func(entry *OpsInsertErrorLogInput) {
		entry.ErrorPhase = "upstream"
		entry.ErrorType = "upstream_error"
		entry.StatusCode = 503
		entry.UpstreamEndpoint = "https://api.example-upstream.com/v1/chat/completions"
		entry.InboundEndpoint = "/v1/chat/completions"
		entry.RequestID = "req-abc-123"
	})

	text := buildFeishuErrorText(entry, 2, entry.CreatedAt)
	for _, want := range []string{"时间：", "影响：", "模型：gpt-5.6-terra", "上游：", "请求ID：req-abc-123", "次数：2"} {
		if !strings.Contains(text, want) {
			t.Fatalf("消息里应保留 %q，实际：%q", want, text)
		}
	}
}

// TestFeishuMessageStaysUnderLimit 造一条信息量最大的消息，确认它仍然短。
func TestFeishuMessageStaysUnderLimit(t *testing.T) {
	longText := strings.Repeat("上游返回了一大段看不懂的内容", 60)
	entry := opsFeishuTestEntry(func(entry *OpsInsertErrorLogInput) {
		entry.ErrorPhase = "upstream"
		entry.ErrorType = "upstream_error"
		entry.StatusCode = 503
		entry.ErrorMessage = longText
		entry.UpstreamEndpoint = "https://api.example-upstream.com/v1/chat/completions"
		entry.InboundEndpoint = "/v1/chat/completions"
		upstreamMessage := longText
		entry.UpstreamErrorMessage = &upstreamMessage
	})

	text := buildFeishuErrorText(entry, 99, entry.CreatedAt)
	assertFeishuTextWithinLimit(t, text)
	if !strings.HasPrefix(text, "【辰数告警】上游返回 503") {
		t.Fatalf("长消息被截断时，第一行的原因也必须完整，实际：%q", text)
	}
	assertFeishuTextHasNoCodeStrings(t, text)
}

// assertFeishuTextHasNoCodeStrings 是验收点的守门人：
// 消息里不能出现 upstream_error / api_error / probe_failed / P1 / P2 / P3 这些代码串。
func assertFeishuTextHasNoCodeStrings(t *testing.T, text string) {
	t.Helper()
	for _, banned := range []string{"upstream_error", "api_error", "probe_failed", "P1", "P2", "P3"} {
		if strings.Contains(text, banned) {
			t.Fatalf("消息里不该出现代码串 %q，实际：%q", banned, text)
		}
	}
}

// assertFeishuTextWithinLimit 确认消息没超长：群里一条糊一屏就是这次要改掉的问题。
func assertFeishuTextWithinLimit(t *testing.T, text string) {
	t.Helper()
	if got := len([]rune(text)); got > opsFeishuMessageMaxRunes {
		t.Fatalf("消息长度 %d 超过上限 %d：%q", got, opsFeishuMessageMaxRunes, text)
	}
}
