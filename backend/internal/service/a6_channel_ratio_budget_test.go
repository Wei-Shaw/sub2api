package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// 本文件只验证一件事（2026-12-01 主人要求）：
// A6 挂掉时，「上游倍率」这一列的取数不许把整页使用记录拖死。
// 这是临时验证脚本，按主人规矩不进 git。

func newRatioServiceForTest(t *testing.T, baseURL string) *A6ChannelRatioService {
	t.Helper()
	settings := NewReconciliationA6SettingsService(nil, nil, ReconciliationA6Config{BaseURL: baseURL}, 7.2)
	return NewA6ChannelRatioService(settings)
}

// 上游卡死时，Resolve 必须在总预算附近返回，而不是等满每个渠道的 10 秒。
func TestA6ChannelRatioResolveHonorsTotalBudget(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block // 模拟「连上了但永远不回」
	}))
	defer srv.Close()
	defer close(block)

	svc := newRatioServiceForTest(t, srv.URL)
	keys := []A6ChannelRatioKey{
		{ChannelID: 1, Model: "gpt-5.6-terra"},
		{ChannelID: 2, Model: "gpt-5.6-terra"},
		{ChannelID: 3, Model: "gpt-5.6-terra"},
	}

	start := time.Now()
	got := svc.Resolve(context.Background(), keys)
	elapsed := time.Since(start)

	if len(got) != 0 {
		t.Fatalf("上游卡死时不该有结果，实际 %v", got)
	}
	// 串行老实现是 3 × 10s = 30s；新实现必须在预算附近返回。
	if elapsed > a6ChannelRatioBudget+700*time.Millisecond {
		t.Fatalf("整次补列耗时 %v，超过总预算 %v", elapsed, a6ChannelRatioBudget)
	}
	t.Logf("上游卡死：%v 返回（预算 %v）", elapsed, a6ChannelRatioBudget)
}

// 上游已经挂掉时，第二次翻页不该再把 1.5 秒重新交一遍。
func TestA6ChannelRatioResolveCachesFailure(t *testing.T) {
	var hits int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		http.Error(w, "upstream down", http.StatusBadGateway)
	}))
	defer srv.Close()

	svc := newRatioServiceForTest(t, srv.URL)
	keys := []A6ChannelRatioKey{{ChannelID: 42, Model: "gpt-5.6-terra"}}

	svc.Resolve(context.Background(), keys)
	first := atomic.LoadInt64(&hits)

	start := time.Now()
	svc.Resolve(context.Background(), keys)
	elapsed := time.Since(start)

	if atomic.LoadInt64(&hits) != first {
		t.Fatalf("冷却期内不该再打上游：第一次 %d 次，第二次变成 %d 次", first, atomic.LoadInt64(&hits))
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("失败冷却期内第二次调用耗时 %v，应该直接返回", elapsed)
	}
	if first != 1 {
		t.Fatalf("一个渠道应只查一次，实际 %d 次", first)
	}
}

// 上游正常但一页有多个渠道时，要并发查，不能一个渠道串 0.3 秒。
func TestA6ChannelRatioResolveIsConcurrent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"items":[{"model_name":"gpt-5.6-terra","realtime_ratio_usd":0.0123}]}}`))
	}))
	defer srv.Close()

	svc := newRatioServiceForTest(t, srv.URL)
	keys := make([]A6ChannelRatioKey, 0, 6)
	for i := 1; i <= 6; i++ {
		keys = append(keys, A6ChannelRatioKey{ChannelID: i, Model: "gpt-5.6-terra"})
	}

	start := time.Now()
	got := svc.Resolve(context.Background(), keys)
	elapsed := time.Since(start)

	if len(got) != 6 {
		t.Fatalf("6 个渠道都该拿到倍率，实际 %d 个：%v", len(got), got)
	}
	if elapsed > 900*time.Millisecond {
		t.Fatalf("6 个渠道耗时 %v，看起来还是串行", elapsed)
	}
	t.Logf("6 个渠道并发：%v", elapsed)
}

// 同一页里渠道重复时只查一次；上游返回的模型名要能对上。
func TestA6ChannelRatioResolveDedupesChannels(t *testing.T) {
	var hits int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"data":{"items":[{"model_name":"gpt-5.6-terra","realtime_ratio_usd":0.02}]}}`)
	}))
	defer srv.Close()

	svc := newRatioServiceForTest(t, srv.URL)
	keys := []A6ChannelRatioKey{
		{ChannelID: 7, Model: "gpt-5.6-terra"},
		{ChannelID: 7, Model: "gpt-5.6-terra"},
		{ChannelID: 7, Model: "gpt-5.6-terra"},
	}
	got := svc.Resolve(context.Background(), keys)
	if len(got) != 1 {
		t.Fatalf("同一渠道同一模型只该有一条结果，实际 %v", got)
	}
	if atomic.LoadInt64(&hits) != 1 {
		t.Fatalf("同一渠道应只查一次，实际 %d 次", hits)
	}
}
