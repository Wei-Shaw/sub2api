package admin

import "github.com/Wei-Shaw/sub2api/internal/pkg/pagination"

// listAllPages reads every page of an offset-paginated list.
// Rows are de-duplicated by ID because a row inserted between two reads shifts
// the following page and would otherwise be returned twice.
func listAllPages[T any](fetch func(page, pageSize int) ([]T, int64, error), id func(T) int64) ([]T, error) {
	var all []T
	seen := make(map[int64]struct{})
	for page := 1; ; page++ {
		batch, _, err := fetch(page, pagination.MaxPageSize)
		if err != nil {
			return nil, err
		}
		for _, item := range batch {
			if _, ok := seen[id(item)]; ok {
				continue
			}
			seen[id(item)] = struct{}{}
			all = append(all, item)
		}
		if len(batch) < pagination.MaxPageSize {
			return all, nil
		}
	}
}
