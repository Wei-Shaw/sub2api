package repository

// Calculate the window inside the atomic UPDATE. A scheduling snapshot may
// predate both a limit change and a month boundary.
const monthZone = `COALESCE(NULLIF(extra->>'quota_reset_timezone',''),'UTC')`
const monthLocalStart = `date_trunc('month',NOW() AT TIME ZONE ` + monthZone + `)`
const monthStart = `(` + monthLocalStart + ` AT TIME ZONE ` + monthZone + `)`
const monthEnd = `((` + monthLocalStart + ` + interval '1 month') AT TIME ZONE ` + monthZone + `)`
const accountQuotaMonthlyIncrementExpr = `
 || CASE WHEN COALESCE((extra->>'quota_monthly_limit')::numeric,0)>0 THEN
 jsonb_build_object(
 'quota_monthly_used', CASE WHEN (extra->>'quota_monthly_start')::timestamptz >= ` + monthStart + `
 THEN COALESCE((extra->>'quota_monthly_used')::numeric,0)+$1 ELSE $1 END,
 'quota_monthly_start', to_char(` + monthStart + ` AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"'),
 'quota_monthly_reset_at', to_char(` + monthEnd + ` AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"'))
 ELSE '{}'::jsonb END`
