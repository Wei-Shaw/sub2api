// Package pagination provides types and helpers for paginated responses.
package pagination

import (
	"math"
	"strings"
)

const (
	SortOrderAsc  = "asc"
	SortOrderDesc = "desc"
)

// MaxPageSize is the largest page Limit allows. Larger page sizes are clamped to it,
// so callers that need every row must read page by page.
const MaxPageSize = 1000

// PaginationParams 分页参数
type PaginationParams struct {
	Page      int
	PageSize  int
	SortBy    string
	SortOrder string
}

// PaginationResult 分页结果
type PaginationResult struct {
	Total    int64
	Page     int
	PageSize int
	Pages    int
	// TotalIsLowerBound is set when an extra row proves there is another page
	// but the query deliberately skipped counting the full result set.
	TotalIsLowerBound bool `json:"-"`
}

// DefaultPagination 默认分页参数
func DefaultPagination() PaginationParams {
	return PaginationParams{
		Page:      1,
		PageSize:  20,
		SortOrder: SortOrderDesc,
	}
}

// Offset 计算偏移量
func (p PaginationParams) Offset() int {
	if p.Page < 1 {
		p.Page = 1
	}
	limit := p.Limit()
	// Saturate the page so both the offset and offset+limit stay within int.
	if p.Page > math.MaxInt/limit {
		p.Page = math.MaxInt / limit
	}
	return (p.Page - 1) * limit
}

// Limit 获取限制数
func (p PaginationParams) Limit() int {
	if p.PageSize < 1 {
		return 20
	}
	if p.PageSize > MaxPageSize {
		return MaxPageSize
	}
	return p.PageSize
}

// NormalizeSortOrder normalizes sort order to asc/desc and falls back to defaultOrder.
func NormalizeSortOrder(order string, defaultOrder string) string {
	switch strings.ToLower(strings.TrimSpace(defaultOrder)) {
	case SortOrderAsc:
		defaultOrder = SortOrderAsc
	default:
		defaultOrder = SortOrderDesc
	}

	switch strings.ToLower(strings.TrimSpace(order)) {
	case SortOrderAsc:
		return SortOrderAsc
	case SortOrderDesc:
		return SortOrderDesc
	default:
		return defaultOrder
	}
}

// NormalizedSortOrder returns the normalized sort order using defaultOrder as fallback.
func (p PaginationParams) NormalizedSortOrder(defaultOrder string) string {
	return NormalizeSortOrder(p.SortOrder, defaultOrder)
}
