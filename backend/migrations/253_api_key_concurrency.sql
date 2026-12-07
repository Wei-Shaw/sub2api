-- Add per-API-key concurrency cap.
-- concurrency: API Key 级并发上限（在途请求数，0 = 不限制）。
-- 语义与 users.concurrency / accounts.concurrency 一致，由 ConcurrencyService 的
-- API Key 槽位（concurrency:api_key:{id}）原子抢占并计数；与用户级/账号级共用同一
-- acquire 脚本、同一释放链与同一 429 语义。
-- 默认 0 保证升级后行为零变化：未配置的 key 仍只做统计（Track），不做准入。
ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS concurrency integer NOT NULL DEFAULT 0;

COMMENT ON COLUMN api_keys.concurrency IS 'API Key 级并发上限（在途请求数）；0 表示不限制；与 users.concurrency / accounts.concurrency 同语义。';
