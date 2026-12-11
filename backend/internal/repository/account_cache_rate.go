package repository

import (
	"context"
	"fmt"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	dbaccount "github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
)

// Some historical Anthropic-compatible rows record cache creation only in
// the 5m/1h fields. OpenAI's 30m/12h fields partition its validated total.
const usageLogCacheCreationTokensSQL = `CASE WHEN ul.cache_creation_tokens > 0 THEN ul.cache_creation_tokens
    ELSE GREATEST(ul.cache_creation_5m_tokens, 0)::bigint + GREATEST(ul.cache_creation_1h_tokens, 0) END`

// Keep the account list and user statistics on the same per-row input basis.
const usageLogCacheRateInputSQL = `ul.input_tokens::bigint + ul.cache_read_tokens + ` + usageLogCacheCreationTokensSQL

func (r *usageLogRepository) GetAccountCacheRates(ctx context.Context, accountIDs []int64, start, end time.Time) (map[int64]*usagestats.AccountCacheRate, error) {
	ids := normalizePositiveInt64IDs(accountIDs)
	result := make(map[int64]*usagestats.AccountCacheRate, len(ids))
	if len(ids) == 0 {
		return result, nil
	}

	// Apply the same account scope as the list in the same snapshot as the token sums.
	pg := entsql.Dialect(dialect.Postgres)
	accounts := pg.Table(dbaccount.Table)
	allowed := pg.Select(accounts.C(dbaccount.FieldID)).From(accounts)
	dbaccount.IDIn(ids...)(allowed)
	dbaccount.DeletedAtIsNil()(allowed)
	if principal := adminaccess.RestrictedFromContext(ctx); principal != nil {
		scope := scopedAdminAccountPredicates(principal.Policy, "accounts.stats.read")
		if len(scope) == 0 {
			return nil, infraerrors.NotFound("SCOPED_ACCOUNT_NOT_FOUND", "账户不存在")
		}
		dbaccount.Or(scope...)(allowed)
	}

	allowedSQL, args := allowed.Query()
	// Use input-side counters from usage logs. V2 probe results, scheduled
	// account tests, and display-round fallback values live in separate tables.
	query := fmt.Sprintf(`SELECT a.id,
		SUM(u.cache_read_tokens)::numeric / NULLIF(SUM(u.total_input), 0), COUNT(u.account_id)
	FROM (%s) a
	LEFT JOIN (
		SELECT account_id, created_at, cache_read_tokens,
			`+usageLogCacheRateInputSQL+` AS total_input
		FROM usage_logs ul
	) u ON u.account_id = a.id AND u.created_at >= $%d AND u.created_at < $%d AND u.total_input > 0
	GROUP BY a.id`, allowedSQL, len(args)+1, len(args)+2)
	q := r.sql
	if tx := dbent.TxFromContext(ctx); tx != nil {
		q = tx
	}
	rows, err := q.QueryContext(ctx, query, append(args, start, end)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var stat usagestats.AccountCacheRate
		if err := rows.Scan(&id, &stat.CacheRate, &stat.SampleCount); err != nil {
			return nil, err
		}
		result[id] = &stat
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(result) != len(ids) {
		return nil, infraerrors.NotFound("SCOPED_ACCOUNT_NOT_FOUND", "账户不存在")
	}
	return result, nil
}
