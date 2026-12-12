# Administrative usage export

`GET /api/v1/admin/usage/export` returns a small projection of usage records for billing reconciliation, auditing, and incremental consumers. It does not change the dashboard's `/usage` API. Send a scoped admin credential with just the global `usage.read` permission as `x-api-key`. This permission can read usage across the deployment, **including client IP addresses**; restrict the credential and protect any local copies. The export never reads or returns the API key value, user/account objects, or request contents, even when called with full administrator access. Responses are not cacheable.

| Parameter | Contract |
| --- | --- |
| `start_time`, `end_time` | RFC3339 with a timezone and up to 6 fractional digits. Start inclusive, end exclusive. Maximum 24 hours per slice. |
| `limit` | Integer 1–1000; default 500. |
| `sort_order` | `asc` (default) or `desc`; sorts by `(created_at, id)` in that direction. |
| `api_key_id` | Optional positive integer; limits rows to one API key. |
| `cursor` | Opaque `next_cursor` from the last page. Keep the same time bounds, key filter and direction; the page size may change. Do not construct cursors yourself. |

Example first page (URL-encode a positive timezone offset, or use UTC):

```http
GET /api/v1/admin/usage/export?start_time=2026-01-01T00:00:00Z&end_time=2026-01-01T01:00:00Z&limit=1000
x-api-key: <usage.read credential>
```

```json
{
  "code": 0,
  "message": "success",
  "data": {
    "items": [{
      "id": 101,
      "api_key_id": 42,
      "user_id": 20,
      "created_at": "2026-01-01T00:04:00.123456Z",
      "actual_cost": 0.0012345678,
      "ip_address": "192.0.2.7",
      "api_key_created_at": "2025-10-15T12:10:00Z"
    }],
    "next_cursor": null
  }
}
```

`actual_cost` is the user's billed cost, not the upstream account's cost. Parse it as a decimal if reconciling billing. `ip_address` is the value recorded at ingestion, or `null`; it is not independently verified by the export. `api_key_created_at` is the creation time on the associated key, or `null` if unavailable. An empty page returns `items: []`; a terminal page returns `next_cursor: null`. There is no total count.

To find the most recent retained row **strictly before** a timestamp for one key, omit `start_time` and supply `end_time`, `api_key_id`, `sort_order=desc`, and `limit=1`. This form does not take or return a cursor. A missing row does not prove the key has never been used: old records may have been deleted.

## Errors and limits

- `400`: malformed times, cursor, filters, or out-of-range limit/window. Correct the request before retrying. `401` means credentials are missing or invalid; `403` means they do not have permission.
- `429`: 60 requests per fixed minute per scoped key (or per admin user for other admin auth), 120 per fixed minute across the deployment's shared Redis, or two active authorized exports per server process. Credential verification also has its own per-process cap of four concurrent requests. The fixed budgets are independent of panel configuration and admin exemptions. Honor `Retry-After`; avoid parallel pagination and sustained traffic at the maximum.
- `503`: rate limiter unavailable or its one-second budget expired (no export is attempted; honor `Retry-After`), authentication completed after its deadline, or the export query exceeded its three-second budget. For query timeouts, back off and try a smaller window or page. Authentication failures retain the normal admin authentication error.

Authorized requests pass the existing admin compliance check after export admission; missing acknowledgement returns `423`. This route uses dedicated connection pools per process: up to two Redis connections, four PostgreSQL connections shared by authentication and compliance, and two PostgreSQL connections for usage reads. Authentication and compliance SQL use socket deadlines, PostgreSQL statement timeouts, and server-side idle transaction timeouts. The usage query has the same protections and runs in a read-only transaction. Export audit entries do not include query strings or result rows.

## Incremental reads

Choose a fixed end time and walk pages to completion. Persist rows idempotently by `id` before advancing your time checkpoint. A fixed interval is **not** a transaction snapshot: a row that becomes visible after pagination has passed its position does not appear in the remaining pages. Reread an overlapping interval on subsequent runs, and reconcile older slices if your application allows late backfills. The overlap bounds what you can recover; it does not recover records never written. The export does not supply deletion notifications or historical versions. When retention/deletion matters, reconcile the affected slices and expire local copies according to your policy.

The query selects at most `limit + 1` rows before looking up key creation times. It uses existing usage timestamp/key indexes and introduces no database migration.
