package service

import (
	"context"
	"sync"
)

// 「全部分组」这次请求**实际由哪个成员分组服务**——从调度带回计费的唯一通路。
//
// 为什么需要它（2026-12-10 主人报的真实账务问题）
// --------------------------------------------
// 全部分组的密钥调度时是「按策略排好候选，然后逐个试，哪个成功用哪个」：
// 低倍率优先 → 先试 0.1 折，失败就换 0.5 折。而计费发生在 handler 里、用的是**原始请求 ctx**，
// 调度循环里塞进 ctx 的成员分组（`ctxkey.Group`、billing group）只活在调度调用内部，
// 回头根本读不到。所以计费只能「按同一个模型再解析一次」，取的是 **候选列表第一个**（0.1 折）。
//
// 结果就是主人看到的那条：**实际是 0.5 折在服务，账却按 0.1 折算** —— 用户被少收钱，
// 盈亏被记成负数。候选第一个 != 实际服务的那个，只要发生过一次「换下一个分组」就会错。
//
// 解法：在请求 ctx 里放一个**可变的小盒子**（ctx 的值本身不能改，但值指向的对象可以），
// 调度成功时把实际成员写进去，计费时优先读它。读不到（老路径 / 图片链路已自行钉好）才回落
// 到原来的「再解析一次」逻辑，行为完全兼容。
type systemDefaultServedMemberKey struct{}

// ServedMemberHolder 一个请求一个，用来把「实际服务的成员分组」从调度带回归账。
//
// 为什么要加锁：同一个请求在极端情况下会并发写（重试 + 并行探测），
// 而 map/指针裸写会触发数据竞争告警（`go test -race` 会红）。锁的粒度是单个请求，开销可以忽略。
type ServedMemberHolder struct {
	mu     sync.RWMutex
	member *Group
}

// NewServedMemberHolder 建一个空盒子（由鉴权中间件放进请求 ctx）。
func NewServedMemberHolder() *ServedMemberHolder {
	return &ServedMemberHolder{}
}

// Set 记下实际服务的成员分组。
//
// 空值 / 全部分组自己都会被忽略：写进来一个「伞」等于没写，反而会让后面的兜底逻辑失效。
func (h *ServedMemberHolder) Set(member *Group) {
	if h == nil || member == nil || member.IsSystemDefault {
		return
	}
	h.mu.Lock()
	h.member = member
	h.mu.Unlock()
}

// Get 取实际服务的成员分组；没写过返回 nil（调用方回落老逻辑）。
func (h *ServedMemberHolder) Get() *Group {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.member
}

// WithServedMemberHolder 在请求 ctx 里放一个空盒子（幂等：已有就原样返回）。
//
// 只给「全部分组」的密钥放（见 middleware.setSystemDefaultRoutingContext）：
// 别的分组不存在「成员分组」这回事，放个空盒子纯属浪费。
func WithServedMemberHolder(ctx context.Context) context.Context {
	if ctx == nil {
		return ctx
	}
	if holder, ok := ctx.Value(systemDefaultServedMemberKey{}).(*ServedMemberHolder); ok && holder != nil {
		return ctx
	}
	return context.WithValue(ctx, systemDefaultServedMemberKey{}, NewServedMemberHolder())
}

// ServedMemberHolderFromContext 取盒子；没有返回 nil。
func ServedMemberHolderFromContext(ctx context.Context) *ServedMemberHolder {
	if ctx == nil {
		return nil
	}
	holder, _ := ctx.Value(systemDefaultServedMemberKey{}).(*ServedMemberHolder)
	return holder
}

// MarkSystemDefaultServedMember 把「这次实际用了哪个成员分组」写进请求 ctx 里的盒子。
//
// 没盒子就静默什么都不做：这条路径在单测、图片链路、以及以后别人复用的调用里都可能没有盒子，
// **绝不能因为少一个盒子就让请求报错**（那会把一个记账修正变成可用性事故）。
func MarkSystemDefaultServedMember(ctx context.Context, member *Group) {
	ServedMemberHolderFromContext(ctx).Set(member)
}

// systemDefaultServedMemberFromContext 计费侧读「实际服务的成员分组」。
func systemDefaultServedMemberFromContext(ctx context.Context) *Group {
	member := ServedMemberHolderFromContext(ctx).Get()
	if member == nil || !IsGroupContextValid(member) || member.IsSystemDefault {
		return nil
	}
	return member
}
