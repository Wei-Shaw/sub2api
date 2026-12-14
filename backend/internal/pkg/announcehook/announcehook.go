// Package announcehook 在公告发布时把内容 POST 给外部的同步桥（QQ 群）。
//
// 设计要点：
//  1. 默认什么都不做 —— 没配 ANNOUNCE_WEBHOOK_URL 时整个包是空操作，不影响任何现有行为。
//  2. 异步发送 + 5 秒超时 —— 公告保存流程不会因为它超时或失败而失败。
//  3. 只写日志，不返回错误 —— 外部系统挂了不能拖累后台。
//
// 环境变量：
//
//	ANNOUNCE_WEBHOOK_URL    例 http://127.0.0.1:8787/push
//	ANNOUNCE_WEBHOOK_TOKEN  可选，会放进 X-Bridge-Token 头
package announcehook

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
)

// Payload 是同步桥 /push 接口认的字段，和 dto.Announcement 对齐。
type Payload struct {
	ID         int64      `json:"id"`
	Title      string     `json:"title"`
	Content    string     `json:"content"`
	Status     string     `json:"status"`
	NotifyMode string     `json:"notify_mode"`
	Targeting  any        `json:"targeting,omitempty"`
	StartsAt   *time.Time `json:"starts_at,omitempty"`
	EndsAt     *time.Time `json:"ends_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// FromAnnouncement 把领域对象翻译成桥要的 JSON。
func FromAnnouncement(a *domain.Announcement) Payload {
	if a == nil {
		return Payload{}
	}
	return Payload{
		ID:         a.ID,
		Title:      a.Title,
		Content:    a.Content,
		Status:     a.Status,
		NotifyMode: a.NotifyMode,
		Targeting:  a.Targeting,
		StartsAt:   a.StartsAt,
		EndsAt:     a.EndsAt,
		CreatedAt:  a.CreatedAt,
		UpdatedAt:  a.UpdatedAt,
	}
}

// webhookURL 返回校验过的同步桥地址。
//
// 只接受 http / https 且必须带主机名：这个地址来自部署环境的 ANNOUNCE_WEBHOOK_URL，
// 不是用户输入，但先挡掉 file:// / gopher:// 这类 scheme 仍然是必要的——
// 万一哪天后台上能改这个地址，至少不会变成任意协议的发包器。
// （gosec 的 G704 会把「变量 URL + client.Do」判成 SSRF，调用点已带 nolint 说明。）
func webhookURL() string {
	raw := strings.TrimSpace(os.Getenv("ANNOUNCE_WEBHOOK_URL"))
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		log.Printf("[announcehook] invalid ANNOUNCE_WEBHOOK_URL: %v", err)
		return ""
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		log.Printf("[announcehook] ANNOUNCE_WEBHOOK_URL scheme must be http(s), got %q", parsed.Scheme)
		return ""
	}
	if parsed.Host == "" {
		log.Printf("[announcehook] ANNOUNCE_WEBHOOK_URL missing host")
		return ""
	}
	return parsed.String()
}

// Fire 异步 POST 一条公告。失败只写日志。
func Fire(p Payload) {
	url := webhookURL()
	if url == "" {
		return
	}
	body, err := json.Marshal(p)
	if err != nil {
		log.Printf("[announcehook] marshal failed: %v", err)
		return
	}
	token := os.Getenv("ANNOUNCE_WEBHOOK_TOKEN")

	go func() {
		req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			log.Printf("[announcehook] build request failed: %v", err)
			return
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		if token != "" {
			req.Header.Set("X-Bridge-Token", token)
		}
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Do(req) //nolint:gosec // 目标地址来自部署环境变量 ANNOUNCE_WEBHOOK_URL，已由 webhookURL() 校验 scheme，不是用户输入；能改这个变量的人本来就能执行任意命令。
		if err != nil {
			log.Printf("[announcehook] post failed: %v", err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 300 {
			log.Printf("[announcehook] unexpected status: %d (id=%d)", resp.StatusCode, p.ID)
			return
		}
		log.Printf("[announcehook] pushed id=%d title=%q", p.ID, p.Title)
	}()
}

// FireIfActive 只在该公告此刻真的对用户可见时才发。
// 草稿、归档、还没到生效时间的，一律不发（桥端也会再挡一次）。
func FireIfActive(a *domain.Announcement, now time.Time) {
	if a == nil {
		return
	}
	if !a.IsActiveAt(now) {
		return
	}
	Fire(FromAnnouncement(a))
}
