-- Migration: 258_add_channel_monitor_reply_judge_mode
--
-- 背景（2026-11-26 主人要求）：
--   「现在的渠道探测只需要回复信息就判定渠道健康，就需要设置一个模板可以在每个探测渠道里选这个模板，
--     因为现在的模板他有强制的去让模型做一个数学题测试智力的」
--
-- 做法：给 body_override_mode 增加第 4 个取值 'reply'（只要求回复）。
--   · 仍然是 adapter 默认请求体 —— **模型名是真的**，不像 replace 那样被 body 钉死，
--     所以同一条渠道下每个模型的健康数据测的还是那个模型；
--   · 只是 prompt 换成一句「回个 OK」，判定改成 HTTP 2xx + 响应文本非空即 operational
--     （逻辑见 backend/internal/service/channel_monitor_checker.go）。
--
-- 为什么不新开 judge_mode 列：body_override_mode 本来就是「这条渠道怎么发探针请求」的开关，
-- 而且请求模板会把它整份快照到渠道上 —— 复用它就能做到「建一个只要求回复的模板、
-- 在每个探测渠道里选它」，既不用动 ent 生成物，也不用改模板应用链路。
--
-- 本迁移只放宽两张表的 CHECK 约束，**不新增列、不改数据**。

-- 1) 请求模板：允许 'reply'
ALTER TABLE channel_monitor_request_templates
    DROP CONSTRAINT IF EXISTS channel_monitor_request_templates_body_mode_check;
ALTER TABLE channel_monitor_request_templates
    ADD CONSTRAINT channel_monitor_request_templates_body_mode_check
    CHECK (body_override_mode IN ('off', 'merge', 'replace', 'reply'));

-- 2) 渠道监控：允许 'reply'（快照自模板，或用户手选）
ALTER TABLE channel_monitors
    DROP CONSTRAINT IF EXISTS channel_monitors_body_mode_check;
ALTER TABLE channel_monitors
    ADD CONSTRAINT channel_monitors_body_mode_check
    CHECK (body_override_mode IN ('off', 'merge', 'replace', 'reply'));
