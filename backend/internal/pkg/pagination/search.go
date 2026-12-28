package pagination

import "strings"

// NormalizeSearch 清洗列表接口的搜索词：去除非法 UTF-8 与首尾空白，并按字符数截断。
// 按字节截断会切断多字节字符，PostgreSQL 会以 invalid byte sequence 拒绝整个查询。
func NormalizeSearch(raw string, maxRunes int) string {
	search := strings.TrimSpace(strings.ToValidUTF8(raw, ""))
	if runes := []rune(search); len(runes) > maxRunes {
		search = strings.TrimSpace(string(runes[:maxRunes]))
	}
	return search
}
