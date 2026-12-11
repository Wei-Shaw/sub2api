-- Migration: 261_channel_monitor_model_probe_body_override
--
-- 「每个模型都能自己选探测方式 / 请求体」（2026-12-11 主人要求）：
--   光有 reasoning_effort + stream_mode 还不够 —— 有的模型要 merge 几个字段，
--   有的模型要整份覆盖（比如某些上游只认固定的 body 形状）。
--   渠道级只有一份 body_override，所有模型共用，满足不了。
--
-- 两列都是「空 = 跟随渠道」（与 provider / endpoint / api_key / reasoning_effort / stream_mode 一致）：
--   body_override_mode：off | merge | replace | reply（空串 = 跟随渠道）
--   body_override：     JSON 对象（NULL = 跟随渠道；非空时按上面那个 mode 生效）
ALTER TABLE channel_monitor_model_probes
    ADD COLUMN IF NOT EXISTS body_override_mode VARCHAR(20) NOT NULL DEFAULT '';

ALTER TABLE channel_monitor_model_probes
    ADD COLUMN IF NOT EXISTS body_override JSONB;

COMMENT ON COLUMN channel_monitor_model_probes.body_override_mode IS
    '该模型单独的请求体处理方式（off/merge/replace/reply）；空串 = 跟随渠道';
COMMENT ON COLUMN channel_monitor_model_probes.body_override IS
    '该模型单独的请求体 JSON；NULL = 跟随渠道';
