-- 「全部分组」：底层默认分组（2026-11-13 主人要求）。
--
-- 需求原文要点：
--   * 这是一个特殊分组，用户建密钥时可以只绑它，用一把密钥调全部模型；
--   * 它自动关联所有「计费类型 = 余额、公开」的已创建分组（订阅型分组不关联）；
--   * **它是底层默认的**：别的分组都被删掉，它依然在。
--
-- 本期只落「身份 + 保护 + 种子行」，**先不接路由**：
--   * is_system_default 标记这一行是系统托管的全部分组；
--   * 部分唯一索引保证全库最多只有一行 TRUE —— 不然会出现两个"全部分组"，
--     用户建密钥时不知道该选哪个；
--   * 种子行的 status 先给 inactive：路由还没做完，现在让客户选中它只会拿到报错。
--     路由做完、验收通过后再手工置 active（那一步才是真正对外开放）。
ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS is_system_default BOOLEAN NOT NULL DEFAULT FALSE;

COMMENT ON COLUMN groups.is_system_default IS
    '是否为系统托管的「全部分组」：删不掉、自动聚合余额计费+公开的分组；全库最多一行 TRUE';

-- 全库最多一行 TRUE（WHERE 子句让它只约束 TRUE 的行，普通分组的 FALSE 不受影响）
CREATE UNIQUE INDEX IF NOT EXISTS idx_groups_single_system_default
    ON groups (is_system_default)
    WHERE is_system_default;

-- 种子行：只在「还没有全部分组」且「这个名字没被占用」时插入。
-- 名字要判是因为 groups.name 上有 groups_name_unique_active 唯一索引（migration 016），
-- 主人若早先手工建过一个叫「全部分组」的分组，这里必须让路而不是让迁移失败。
INSERT INTO groups (
    name, description, platform, rate_multiplier, is_exclusive, status,
    subscription_type, default_validity_days, claude_code_only,
    long_context_pricing_enabled, is_system_default, model_rate_multipliers
)
SELECT
    '全部分组',
    '系统托管：自动关联所有「余额计费 + 公开」的分组，一把密钥即可调用全部模型；不能删除。',
    'composite',
    1.0,
    FALSE,
    'inactive',
    'standard',
    30,
    FALSE,
    TRUE,
    TRUE,
    '{}'::jsonb
WHERE NOT EXISTS (SELECT 1 FROM groups WHERE is_system_default)
  AND NOT EXISTS (
      SELECT 1 FROM groups WHERE name = '全部分组' AND deleted_at IS NULL
  );
