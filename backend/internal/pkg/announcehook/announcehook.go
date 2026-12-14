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
	"os"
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

// Fire 异步 POST 一条公告。失败只写日志。
func Fire(p Payload) {
	url := os.Getenv("ANNOUNCE_WEBHOOK_URL")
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
		resp, err := client.Do(req)
		if err != nil {
			log.Printf("[announcehook] post failed: %v", err)
			return
		}
		defer resp.Body.Close()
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
