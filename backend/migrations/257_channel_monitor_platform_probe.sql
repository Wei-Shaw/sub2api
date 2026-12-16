-- Migration: 257_channel_monitor_platform_probe
--
-- 两件事：① 渠道监控加「平台大类」列；② 新增「每模型探针」表。
--
-- 为什么要有 ① 平台大类
-- ----------------------
-- 原来的 channel_monitors.provider 是探针代码里的枚举（openai / anthropic /
-- gemini / grok / kimi / zhipu / deepseek / minimax / antigravity / opencode_go），
-- 它在后台和模型广场上是按「平台」给别人看的（google / xai …），两边名字对不上，
-- 页面只能靠前端再写一张映射表猜。显式落成一列以后，「这条渠道属于哪个平台」
-- 就是用户自己能选、能改的东西，后面接「同一平台不同协议」的上游时分组也不会散。
--
-- 为什么要有 ② 每模型探针
-- ----------------------
-- 一条渠道监控原来只有一套 endpoint + api_key，探活时所有模型共用。实际运维中
-- 经常遇到「同一个渠道里某个模型必须走另一家上游 / 必须换一把 key」，共用一套
-- 设置要么根本探不通，要么探出来的健康度不是用户真实拿到的体验。
-- 所以给单个模型留一份可覆盖的设置：平台 / 上游网址 / key 任一项留空，就跟着
-- 所属渠道走（读取侧 COALESCE 兜底），不会因为多了一张表就变成两套真相。
--
-- 安全注意：这一列存的是密文（AES-256-GCM，复用现有 SecretEncryptor），
-- 永远不出现在任何接口响应里；接口只回 api_key_masked（前 4 位 + ***），
-- 跟渠道自己的 api_key_masked 一个口径。

-- ① 平台大类。存量行先用空串占位，紧接着用 provider 回填，所以读取侧拿到的
-- 一定是有值的；写成 NOT NULL DEFAULT '' 而不是可空，是为了让读取侧少判一次 NULL。
ALTER TABLE channel_monitors
    ADD COLUMN IF NOT EXISTS platform VARCHAR(50) NOT NULL DEFAULT '';

COMMENT ON COLUMN channel_monitors.platform IS
    '渠道所属平台大类（openai/anthropic/google/deepseek/xai/kimi/zhipu/minimax…），后台按它分组展示；空串表示沿用 provider';

-- 回填：只在还没填过的行上写，重复执行不会覆盖人工改过的值。
UPDATE channel_monitors
SET platform = provider
WHERE platform = '';

-- 后台按平台分组列出渠道，按这一列过滤，加索引避免全表扫。
CREATE INDEX IF NOT EXISTS idx_channel_monitors_platform
    ON channel_monitors (platform);

-- ② 每模型探针表。
--
-- 三列允许空串（而不是可空），因为「留空 = 跟随渠道」是一个有意义的业务状态，
-- 用它比用 NULL 更容易在 SQL 里写 COALESCE(endpoint_override, monitor.endpoint)。
-- 这里刻意用 DEFAULT '' 而不是 NOT NULL 无默认：以后加新列时老行不用回填。
CREATE TABLE IF NOT EXISTS channel_monitor_model_probes (
    id                BIGSERIAL   PRIMARY KEY,
    monitor_id        BIGINT      NOT NULL REFERENCES channel_monitors(id) ON DELETE CASCADE,
    model             VARCHAR(200) NOT NULL,
    provider          VARCHAR(50)  NOT NULL DEFAULT '',
    endpoint          VARCHAR(500) NOT NULL DEFAULT '',
    api_key_encrypted TEXT         NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE channel_monitor_model_probes IS
    '渠道监控下「某个模型」的专属探针设置：平台/上游网址/key 留空即跟随所属渠道';
COMMENT ON COLUMN channel_monitor_model_probes.model IS
    '模型名，必须能在所属渠道的 primary_model / extra_models 里找到，否则这条设置不会生效';
COMMENT ON COLUMN channel_monitor_model_probes.provider IS
    '该模型探活时使用的 provider 协议；空串表示跟随渠道的 provider';
COMMENT ON COLUMN channel_monitor_model_probes.endpoint IS
    '该模型单独打的上游地址；空串表示跟随渠道的 endpoint';
COMMENT ON COLUMN channel_monitor_model_probes.api_key_encrypted IS
    '该模型单独的 API Key 密文（AES-256-GCM）；空串表示跟随渠道的 key；任何接口都不回明文';

-- 一个渠道下同一个模型只能有一条专属探针。用唯一索引而不是 UNIQUE 约束：
-- 两者都会建索引，但「索引已存在就跳过」这样写才能让整个迁移重跑不报错。
CREATE UNIQUE INDEX IF NOT EXISTS uq_channel_monitor_model_probes_monitor_model
    ON channel_monitor_model_probes (monitor_id, model);

-- 按渠道读全部探针是主要读法（列表页一次取一批渠道），加普通索引防止全表扫。
CREATE INDEX IF NOT EXISTS idx_channel_monitor_model_probes_monitor_id
    ON channel_monitor_model_probes (monitor_id);
