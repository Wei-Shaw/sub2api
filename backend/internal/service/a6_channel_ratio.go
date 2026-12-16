package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A6ChannelRatioKey 标识「某个 A6 渠道上的某个模型」。
//
// 为什么要带模型：A6 的渠道倍率是**按渠道 + 模型**给的（同一渠道的不同模型
// realtime_ratio_usd 并不相同，实测渠道 1926 的三个模型分别是
// 0.006948 / 0.0066996 / 0.008346）。
type A6ChannelRatioKey struct {
	ChannelID int
	Model     string
}

// a6ChannelRatioCacheTTL 渠道倍率的缓存时长。
//
// 倍率不会秒级变化，而使用记录一页可能有几十个不同渠道；不缓存的话每翻一页
// 都要对 A6 发几十次请求。10 分钟足够新鲜，也足够省。
const a6ChannelRatioCacheTTL = 10 * time.Minute

// a6ChannelRatioTimeout 单次查询超时（公开接口，很快）。
const a6ChannelRatioTimeout = 10 * time.Second

// a6ChannelRatioBudget 一次「给整页使用记录补倍率」最多允许占用多久。
//
// 为什么必须有这个总预算（2026-12-01 主人要求）：
// 这一列是**纯展示**用的，上游 A6 挂掉的时候，它绝不能让整页记录一起出不来。
// 之前是「每个渠道串行、各等 10 秒」，一页 3 个渠道就 30 秒，正好撞上前端 30 秒
// 的请求超时 —— 结果是浏览器先放弃、页面只剩一张空表，而数据库里的记录其实一条没少。
// 现在整次补列共用 1.5 秒：超了就当作「上游没返回」，页面照常返回，这一列显示「—」。
const a6ChannelRatioBudget = 1500 * time.Millisecond

// a6ChannelRatioConcurrency 同时向 A6 发几个渠道查询。
//
// 单次实测约 0.5 秒；串行查 8 个渠道就是 4 秒，并发之后一批就能回来。
// 上限压住是为了不把上游公开接口打成压力源。
const a6ChannelRatioConcurrency = 6

// a6ChannelRatioFailureTTL 上游没返回之后的冷却时间。
//
// 失败的渠道不进长缓存（10 分钟），但也**不能什么都不记**：否则上游一挂，
// 每翻一页、每换一次筛选，都要把这份 1.5 秒的等待重新交一遍。冷却期内
// 直接判「这次也没有」，页面立刻出。
const a6ChannelRatioFailureTTL = 30 * time.Second

type a6ChannelRatioCacheEntry struct {
	ratios    map[string]float64 // model → realtime_ratio_usd
	expiresAt time.Time
	// err 非 nil 表示这条是「上游没返回」的冷却记录（ratios 为 nil）。
	err error
}

// A6ChannelRatioService 查询 A6 渠道的实时倍率（realtime_ratio_usd）。
//
// 数据来源是 A6 的**公开**市场接口
//
//	GET {base}/api/marketplace/public/channels/search?channel_id=<id>
//
// 该接口不需要鉴权，所以这里**刻意不带 Authorization**：带着一个过期的面板令牌
// 去请求公开接口，反而可能被上游以 401 拒掉，把一个纯展示用的功能变成新的故障点。
type A6ChannelRatioService struct {
	settings *ReconciliationA6SettingsService
	client   *http.Client

	mu    sync.Mutex
	cache map[int]a6ChannelRatioCacheEntry
}

// NewA6ChannelRatioService 构造渠道倍率查询服务。
func NewA6ChannelRatioService(settings *ReconciliationA6SettingsService) *A6ChannelRatioService {
	return &A6ChannelRatioService{
		settings: settings,
		client:   &http.Client{Timeout: a6ChannelRatioTimeout},
		cache:    make(map[int]a6ChannelRatioCacheEntry),
	}
}

// Resolve 批量解析渠道倍率，返回 map["<channelID>|<model>"]倍率。
//
// 取不到的键不会出现在结果里（调用方按「没有就显示 —」处理）：
// 上游超时、渠道已下架、模型对不上都属于正常情况，不该让整页使用记录失败。
//
// 整个调用有 a6ChannelRatioBudget 的总预算：上游挂掉时宁可这一列没值，
// 也必须让调用方在 1.5 秒内拿到结果、把记录照常显示出去。
func (s *A6ChannelRatioService) Resolve(ctx context.Context, keys []A6ChannelRatioKey) map[string]float64 {
	out := make(map[string]float64, len(keys))
	if s == nil || s.settings == nil || len(keys) == 0 {
		return out
	}
	base := strings.TrimRight(strings.TrimSpace(s.settings.Effective(ctx).BaseURL), "/")
	if base == "" {
		return out
	}

	byChannel := make(map[int][]string, len(keys))
	for _, k := range keys {
		if k.ChannelID <= 0 || strings.TrimSpace(k.Model) == "" {
			continue
		}
		byChannel[k.ChannelID] = append(byChannel[k.ChannelID], strings.TrimSpace(k.Model))
	}
	if len(byChannel) == 0 {
		return out
	}

	// 整次补列共用一个截止时间：上游再慢，这里最多占用 a6ChannelRatioBudget。
	// 父 ctx 已经有更早的截止时间时，WithTimeout 会取更早的那个，不会把它拖长。
	ctx, cancel := context.WithTimeout(ctx, a6ChannelRatioBudget)
	defer cancel()

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	sem := make(chan struct{}, a6ChannelRatioConcurrency)
	for channelID, models := range byChannel {
		wg.Add(1)
		go func(channelID int, models []string) {
			defer wg.Done()
			// 名额满了就先等；预算用完就干脆不查了，直接按「没返回」处理。
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			ratios, err := s.channelRatios(ctx, base, channelID)
			if err != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, model := range models {
				if v, ok := ratios[model]; ok {
					out[a6ChannelRatioKeyString(channelID, model)] = v
				}
			}
		}(channelID, models)
	}
	wg.Wait()
	return out
}

// ChannelRatio 是 Resolve 的单项便捷入口。
func (s *A6ChannelRatioService) ChannelRatio(ctx context.Context, channelID int, model string) (float64, bool) {
	m := s.Resolve(ctx, []A6ChannelRatioKey{{ChannelID: channelID, Model: model}})
	v, ok := m[a6ChannelRatioKeyString(channelID, model)]
	return v, ok
}

func a6ChannelRatioKeyString(channelID int, model string) string {
	return strconv.Itoa(channelID) + "|" + model
}

// channelRatios 取单个渠道的「模型 → 倍率」表，带缓存。
//
// 缓存里存两种记录：成功（10 分钟）和「上游没返回」（a6ChannelRatioFailureTTL）。
// 失败也要记，是因为上游挂掉时最容易发生的就是「每翻一页都重新等一遍」——
// 那会把一个只影响一列的问题，放大成整页用不了。
func (s *A6ChannelRatioService) channelRatios(ctx context.Context, base string, channelID int) (map[string]float64, error) {
	now := time.Now()
	s.mu.Lock()
	if e, ok := s.cache[channelID]; ok && now.Before(e.expiresAt) {
		s.mu.Unlock()
		return e.ratios, e.err
	}
	s.mu.Unlock()

	ratios, err := s.fetchChannelRatios(ctx, base, channelID)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.cache[channelID] = a6ChannelRatioCacheEntry{expiresAt: now.Add(a6ChannelRatioFailureTTL), err: err}
		return nil, err
	}
	s.cache[channelID] = a6ChannelRatioCacheEntry{ratios: ratios, expiresAt: now.Add(a6ChannelRatioCacheTTL)}
	return ratios, nil
}

func (s *A6ChannelRatioService) fetchChannelRatios(ctx context.Context, base string, channelID int) (map[string]float64, error) {
	endpoint := fmt.Sprintf("%s/api/marketplace/public/channels/search?channel_id=%s&page=1&page_size=100",
		base, url.QueryEscape(strconv.Itoa(channelID)))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "sub2api-admin-usage")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16)); _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("a6 channel ratio: unexpected status %d", resp.StatusCode)
	}
	var envelope struct {
		Data struct {
			Items []struct {
				ModelName        string   `json:"model_name"`
				RealtimeRatioUSD *float64 `json:"realtime_ratio_usd"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return nil, err
	}

	out := make(map[string]float64, len(envelope.Data.Items))
	for _, item := range envelope.Data.Items {
		if item.RealtimeRatioUSD == nil {
			continue
		}
		model := strings.TrimSpace(item.ModelName)
		if model == "" {
			continue
		}
		out[model] = *item.RealtimeRatioUSD
	}
	return out, nil
}
