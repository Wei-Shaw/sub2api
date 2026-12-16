-- Migration: 260_channel_monitor_model_probe_effort_stream
--
-- 「每个模型各自设思考和流式」（2026-12-11 主人要求）：
--   在 codex-官方0.1折 里，gpt-5.5 要用 low + 非流式，gpt-6.1-sol 要用 high + 流式 ——
--   现在渠道级只有一份请求体（body_override），所有模型共用，满足不了。
--
-- 这里只加两列**可空覆盖项**，空串 = 继续跟随渠道（与 provider / endpoint / api_key 同一套约定）：
--   reasoning_effort：minimal | low | medium | high | xhigh（空串 = 跟随渠道）
--   stream_mode：      stream | non_stream（空串 = 跟随渠道）
--
-- 为什么不做成「每个模型存一整份 body_override」：那样同一个渠道里 14 个模型要维护 14 份
-- JSON，改一处漏一处；真正会变的只有「思考强度」和「流式」两个开关，加两列就够，
-- 前端也只需要两个下拉。
ALTER TABLE channel_monitor_model_probes
    ADD COLUMN IF NOT EXISTS reasoning_effort VARCHAR(20) NOT NULL DEFAULT '';

ALTER TABLE channel_monitor_model_probes
    ADD COLUMN IF NOT EXISTS stream_mode VARCHAR(20) NOT NULL DEFAULT '';

COMMENT ON COLUMN channel_monitor_model_probes.reasoning_effort IS
    '该模型单独指定的思考强度（minimal/low/medium/high/xhigh）；空串 = 跟随渠道的 body_override';
COMMENT ON COLUMN channel_monitor_model_probes.stream_mode IS
    '该模型单独的流式设置（stream/non_stream）；空串 = 跟随渠道的 body_override';
