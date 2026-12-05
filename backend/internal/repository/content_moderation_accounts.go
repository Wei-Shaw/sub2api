package repository

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

const (
	defaultModerationAccountSearchLimit = 20
	maxModerationAccountSearchLimit     = 50
	maxModerationAccountSearchRunes     = 100
)

func escapeModerationLikePattern(raw string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(raw)
}

// truncateModerationAccountSearch 清洗非法 UTF-8 并按字符截断，避免 PG 拒绝截断出的半个多字节字符。
func truncateModerationAccountSearch(raw string) string {
	search := strings.TrimSpace(strings.ToValidUTF8(raw, ""))
	if utf8.RuneCountInString(search) > maxModerationAccountSearchRunes {
		search = strings.TrimSpace(string([]rune(search)[:maxModerationAccountSearchRunes]))
	}
	return search
}

func (r *contentModerationRepository) SearchModerationAccounts(
	ctx context.Context,
	filter service.ContentModerationAccountSearchFilter,
) ([]service.ContentModerationExcludedAccount, error) {
	if r == nil || r.db == nil {
		return []service.ContentModerationExcludedAccount{}, nil
	}
	if !filter.AllGroups && len(filter.GroupIDs) == 0 {
		return []service.ContentModerationExcludedAccount{}, nil
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = defaultModerationAccountSearchLimit
	}
	if limit > maxModerationAccountSearchLimit {
		limit = maxModerationAccountSearchLimit
	}

	var (
		conditions = []string{"a.deleted_at IS NULL"}
		args       = make([]any, 0, 4)
		exactID    int64
		hasExactID bool
	)

	if !filter.AllGroups {
		args = append(args, pq.Array(filter.GroupIDs))
		conditions = append(conditions, fmt.Sprintf(
			"EXISTS (SELECT 1 FROM account_groups ag WHERE ag.account_id = a.id AND ag.group_id = ANY($%d))",
			len(args),
		))
	}

	search := truncateModerationAccountSearch(filter.Search)
	if search != "" {
		idCandidate := strings.TrimSpace(strings.TrimPrefix(search, "#"))
		if parsedID, err := strconv.ParseInt(idCandidate, 10, 64); err == nil && parsedID > 0 {
			exactID = parsedID
			hasExactID = true
		}

		likeArg := "%" + escapeModerationLikePattern(search) + "%"
		args = append(args, likeArg)
		likeIdx := len(args)

		if hasExactID {
			args = append(args, exactID)
			idIdx := len(args)
			conditions = append(conditions, fmt.Sprintf("(a.id = $%d OR a.name ILIKE $%d ESCAPE '\\')", idIdx, likeIdx))
		} else {
			conditions = append(conditions, fmt.Sprintf("a.name ILIKE $%d ESCAPE '\\'", likeIdx))
		}
	}

	orderClause := "a.name ASC, a.id ASC"
	if hasExactID {
		args = append(args, exactID)
		orderClause = fmt.Sprintf("CASE WHEN a.id = $%d THEN 0 ELSE 1 END ASC, a.name ASC, a.id ASC", len(args))
	}

	args = append(args, limit)
	limitIdx := len(args)

	query := fmt.Sprintf(`
SELECT a.id, a.name, a.platform, a.type
FROM accounts a
WHERE %s
ORDER BY %s
LIMIT $%d`,
		strings.Join(conditions, " AND "),
		orderClause,
		limitIdx,
	)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("search moderation accounts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items := make([]service.ContentModerationExcludedAccount, 0, limit)
	for rows.Next() {
		var item service.ContentModerationExcludedAccount
		if err := rows.Scan(&item.ID, &item.Name, &item.Platform, &item.Type); err != nil {
			return nil, fmt.Errorf("scan moderation account: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate moderation accounts: %w", err)
	}
	return items, nil
}

func (r *contentModerationRepository) ListModerationAccountsByIDs(
	ctx context.Context,
	ids []int64,
) ([]service.ContentModerationExcludedAccount, error) {
	if r == nil || r.db == nil || len(ids) == 0 {
		return []service.ContentModerationExcludedAccount{}, nil
	}

	rows, err := r.db.QueryContext(ctx, `
SELECT a.id, a.name, a.platform, a.type
FROM accounts a
WHERE a.deleted_at IS NULL AND a.id = ANY($1)`,
		pq.Array(ids),
	)
	if err != nil {
		return nil, fmt.Errorf("list moderation accounts by ids: %w", err)
	}
	defer func() { _ = rows.Close() }()

	byID := make(map[int64]service.ContentModerationExcludedAccount, len(ids))
	for rows.Next() {
		var item service.ContentModerationExcludedAccount
		if err := rows.Scan(&item.ID, &item.Name, &item.Platform, &item.Type); err != nil {
			return nil, fmt.Errorf("scan moderation account by id: %w", err)
		}
		byID[item.ID] = item
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate moderation accounts by id: %w", err)
	}

	out := make([]service.ContentModerationExcludedAccount, 0, len(ids))
	for _, id := range ids {
		if item, ok := byID[id]; ok {
			out = append(out, item)
		}
	}
	return out, nil
}
