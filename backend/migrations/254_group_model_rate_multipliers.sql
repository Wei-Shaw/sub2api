-- 分组「逐模型倍率」（2026-11-13 主人要求）。
--
-- 背景：一个分组原来只能设一个统一倍率（groups.rate_multiplier），整个分组
-- 所有模型一个价。但同一个分组里的模型上游成本差很多（例如 claude-fable-5-2
-- 比 5.1 便宜 20%），一刀切的结果是「要么某些模型亏损、要么某些模型贵到没人用」。
-- 所以给分组加一张「模型 → 倍率」表：
--   * 空对象 {} = 保持现状：整个分组仍然用 rate_multiplier（老分组不受影响）；
--   * 命中模型 = 该模型用这里配的倍率，rate_multiplier 只当没配时的兜底。
--
-- 优先级（从高到低）：用户专属倍率 > 逐模型倍率 > 分组统一倍率 > 系统默认。
-- 用户专属倍率仍然最高，语义与改造前一致（专属客户谈好的价不该被模型表盖掉）。
ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS model_rate_multipliers JSONB NOT NULL DEFAULT '{}'::jsonb;

COMMENT ON COLUMN groups.model_rate_multipliers IS
    '分组逐模型倍率：{"模型名": 倍率}；命中即覆盖 rate_multiplier，空对象表示沿用统一倍率';
