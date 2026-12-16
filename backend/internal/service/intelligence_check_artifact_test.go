//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 「探测成功但没有画面」的根因（2026-12-11 线上）：上游把输出截断，
// 我们仍然抓到了半截 <svg>，于是 has_html=true，卡片和预览都渲染成空白。
//
// 现场样本（run 855 / gemini-4-argon）：456 字节，结尾停在半个 <linearGradient>，
// 没有 </svg>。
func TestIsCompleteIntelligenceArtifact(t *testing.T) {
	cases := []struct {
		name string
		html string
		want bool
	}{
		{
			name: "完整页面",
			html: "<!DOCTYPE html><html><body><p>ok</p></body></html>",
			want: true,
		},
		{
			name: "完整页面（小写 html 标签）",
			html: `<html lang="zh"><body>hi</body></html>`,
			want: true,
		},
		{
			name: "被截断的页面：没有 </html>",
			html: "<!DOCTYPE html><html><body><p>ok</p>",
			want: false,
		},
		{
			name: "完整的裸 SVG",
			html: `<svg viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></svg>`,
			want: true,
		},
		{
			name: "被截断的裸 SVG（线上 run 855 的形态）",
			html: `<svg class="scene" viewBox="0 0 1000 700"><defs><linearGradient id="sky"><stop offset="0%" stop-color="#a9d6e5" /><stop offset="94%" stop-color="#fde2b8" /></linearGradient>`,
			want: false,
		},
		{
			name: "空串",
			html: "   ",
			want: false,
		},
		{
			name: "既不是页面也不是 SVG",
			html: "<div>hello</div>",
			want: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, isCompleteIntelligenceArtifact(c.html))
		})
	}
}
