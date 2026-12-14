-- API Key 的「智能切换」与「分组策略」（2026-11-13 主人要求）。
--
-- 客户原文第 3 条：密钥支持「智能切换」和「分组策略」两个功能（**只针对「全部分组」**）——
-- 某个模型有多个分组、多个倍率时，可以选低倍率优先或高倍率优先。
-- 主人补充的交互口径（2026-11-13 22:41 原话）：
--   「打开智能切换之后可以显示分组策略……关闭智能切换之后就不会显示分组策略，
--     自然也就没有这个选倍率的」
-- 即：smart_switch 是总开关，group_strategy 只在它打开时才由用户选择。
--
-- 默认值：smart_switch = TRUE、group_strategy = 'lowest_rate'。
-- 理由：全部分组本来就要"自动找到支持该模型的分组"，默认打开才符合直觉；
-- 而倍率策略默认低倍率优先（对客户更便宜，也是主人一开始的口径）。
-- 这两个字段对**没有绑全部分组**的密钥完全没有影响。
ALTER TABLE api_keys
    ADD COLUMN IF NOT EXISTS smart_switch BOOLEAN NOT NULL DEFAULT TRUE;

ALTER TABLE api_keys
    ADD COLUMN IF NOT EXISTS group_strategy VARCHAR(20) NOT NULL DEFAULT 'lowest_rate';

COMMENT ON COLUMN api_keys.smart_switch IS
    '智能切换：绑「全部分组」时，首选分组不支持该模型/没有可用账号时是否换下一个候选分组。仅对全部分组有意义';

COMMENT ON COLUMN api_keys.group_strategy IS
    '分组策略：lowest_rate=低倍率优先（默认）/ highest_rate=高倍率优先。仅当 smart_switch 打开时由用户选择，仅对全部分组有意义';
