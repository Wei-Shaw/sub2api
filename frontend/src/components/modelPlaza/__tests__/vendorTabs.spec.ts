/**
 * 厂商分档纯函数的单测。
 *
 * 这一版最容易错的两件事都钉在这里：
 *   1. 厂商**不能**按 `group.platform` 判断（codex / DeepSeek / GLM / Gemini / Grok / Qwen 六个分组
 *      在库里 platform 全是 `openai`），只能按模型名前缀；
 *   2. codex 的 14 个模型在 3 个分组里各有一份，必须一个模型只留一张卡（取折扣最大的那份），
 *      否则 Pro 页会出现 42 张重复卡。
 */
import { describe, expect, it } from 'vitest'

import type { ModelPlazaGroup, PlazaModel } from '@/api/modelPlaza'
import {
  PLAZA_VENDOR_LABELS,
  PLAZA_VENDOR_ORDER,
  PLAZA_VENDOR_OTHER,
  buildImageModels,
  buildVendorModels,
  isProHiddenModel,
  plazaModelRate,
  plazaVendorOf,
} from '../vendorTabs'

/** 一个带价的模型（per token，和接口口径一致）。 */
function model(name: string, extra: Partial<PlazaModel> = {}): PlazaModel {
  return {
    name,
    platform: 'openai',
    pricing: {
      billing_mode: 'token',
      input_price: 5e-6,
      output_price: 3e-5,
      cache_write_price: null,
      cache_read_price: null,
      image_input_price: null,
      image_output_price: null,
      per_request_price: null,
      intervals: [],
    },
    official_pricing: {
      input_price: 5e-6,
      output_price: 3e-5,
      cache_write_price: null,
      cache_read_price: null,
    },
    ...extra,
  }
}

function group(
  id: number,
  name: string,
  models: PlazaModel[],
  extra: Partial<ModelPlazaGroup> = {},
): ModelPlazaGroup {
  return {
    id,
    name,
    description: '',
    platform: 'openai',
    subscription_type: 'standard',
    rate_multiplier: 1.5,
    peak_rate_enabled: false,
    peak_start: '',
    peak_end: '',
    peak_rate_multiplier: 1,
    is_exclusive: false,
    image_rate_independent: false,
    image_rate_multiplier: 1,
    video_rate_independent: false,
    video_rate_multiplier: 1,
    long_context_pricing_enabled: true,
    models,
    ...extra,
  }
}

describe('plazaVendorOf —— 按模型名前缀分厂商（不看 platform）', () => {
  it('7 个厂商各按自己的前缀认领模型', () => {
    // codex 有两个前缀：gpt-* 与 codex-*
    expect(plazaVendorOf('gpt-5.1-codex')).toBe('codex')
    expect(plazaVendorOf('gpt-5-mini')).toBe('codex')
    expect(plazaVendorOf('codex-mini-latest')).toBe('codex')

    expect(plazaVendorOf('claude-opus-4-1')).toBe('Claude')
    expect(plazaVendorOf('claude-3-5-haiku')).toBe('Claude')
    expect(plazaVendorOf('deepseek-chat')).toBe('DeepSeek')
    expect(plazaVendorOf('deepseek-r1')).toBe('DeepSeek')
    expect(plazaVendorOf('glm-4.6')).toBe('GLM')
    expect(plazaVendorOf('glm-4.5-air')).toBe('GLM')
    expect(plazaVendorOf('gemini-2.5-pro')).toBe('Gemini')
    expect(plazaVendorOf('gemini-3-pro-preview')).toBe('Gemini')
    expect(plazaVendorOf('grok-4')).toBe('Grok')
    expect(plazaVendorOf('grok-code-fast-1')).toBe('Grok')
    // qwen 刻意不带横线：库里 qwen3-max 与 qwen-max 两种写法都有。
    expect(plazaVendorOf('qwen3-max')).toBe('Qwen')
    expect(plazaVendorOf('qwen-max')).toBe('Qwen')
    expect(plazaVendorOf('qwen2.5-72b-instruct')).toBe('Qwen')
  })

  it('认不出来的模型落「其他」，既不硬塞给某个厂商、也不报错', () => {
    expect(plazaVendorOf('o3-mini')).toBe(PLAZA_VENDOR_OTHER)
    expect(plazaVendorOf('sora-2')).toBe(PLAZA_VENDOR_OTHER)
    expect(plazaVendorOf('veo-3')).toBe(PLAZA_VENDOR_OTHER)
    expect(plazaVendorOf('')).toBe(PLAZA_VENDOR_OTHER)
    expect(plazaVendorOf(null)).toBe(PLAZA_VENDOR_OTHER)
    expect(plazaVendorOf(undefined)).toBe(PLAZA_VENDOR_OTHER)
  })

  it('⚠️ gpt-image-* 会落进 codex（主人给的前缀规则就是 gpt- → codex）', () => {
    // 这条不是「顺手加的特例」，而是把既有规则的后果钉下来：
    // 如果主人希望生图分组单独一档，改规则时要同时改这条断言，不能悄悄分叉。
    expect(plazaVendorOf('gpt-image-2')).toBe('codex')
  })

  it('大小写与首尾空格不影响判断', () => {
    expect(plazaVendorOf(' GPT-5 ')).toBe('codex')
    expect(plazaVendorOf('Claude-Opus-4-1')).toBe('Claude')
    expect(plazaVendorOf('QWEN3-MAX')).toBe('Qwen')
  })
})

describe('按钮顺序与文案', () => {
  it('顺序是主人定的那 7 个，other 不在其中（由视图追加到末尾）', () => {
    expect(PLAZA_VENDOR_ORDER).toEqual([
      'codex',
      'Claude',
      'DeepSeek',
      'GLM',
      'Gemini',
      'Grok',
      'Qwen',
    ])
    expect(PLAZA_VENDOR_ORDER).not.toContain(PLAZA_VENDOR_OTHER)
    expect(PLAZA_VENDOR_LABELS.codex).toBe('codex')
    expect(PLAZA_VENDOR_LABELS.GLM).toBe('GLM')
    // 「其他」要翻译，文案交给 i18n，这里留空串是刻意的。
    expect(PLAZA_VENDOR_LABELS.other).toBe('')
  })
})

describe('plazaModelRate —— 生效倍率（模型级 > 用户专属 > 分组统一）', () => {
  it('模型级倍率优先', () => {
    const g = group(1, 'A', [], { rate_multiplier: 1 })
    expect(plazaModelRate(model('gpt-5', { rate_multiplier: 0.2 }), g)).toBe(0.2)
  })

  it('没有模型级倍率时回落用户专属，再回落分组统一', () => {
    expect(plazaModelRate(model('gpt-5'), group(1, 'A', [], { rate_multiplier: 0.3 }))).toBe(0.3)
    expect(
      plazaModelRate(
        model('gpt-5'),
        group(1, 'A', [], { rate_multiplier: 0.3, user_rate_multiplier: 0.1 }),
      ),
    ).toBe(0.1)
  })
})

describe('buildVendorModels —— 一个模型 × 一个渠道（分组）= 一张卡（2026-12-12 定稿）', () => {
  /*
    ⚠️ 这条规则被主人改过两次，别再按旧注释理解：
    旧（2026-11-24）：一个模型只留最便宜那一份 → codex 14 个模型 3 个分组只出 14 张卡。
    中（2026-12-12 上午）：按「模型 + 生效倍率」拆 → 同倍率的两个渠道被并成一张卡。
    今（2026-12-12 下午 15:50）：「同一个模型在三个渠道，那就显示三个渠道的探测情况」
        → 按「模型 + 分组」拆。一个分组 = 一条渠道，卡片上那条健康条就是这个渠道自己的探测。
  */
  it('同一模型在 3 个 codex 分组里各有一份时，出 3 张卡（倍率从便宜到贵）', () => {
    // 三个分组的顺序刻意打乱：证明不是「谁最后来谁赢」，而是真的在按倍率排。
    const groups = [
      group(1, 'codex-官方0.3折', [model('gpt-5'), model('codex-mini-latest')], {
        rate_multiplier: 0.3,
      }),
      group(2, 'codex-官方0.1折', [model('gpt-5'), model('codex-mini-latest')], {
        rate_multiplier: 0.1,
      }),
      group(3, 'codex-官方0.5折', [model('gpt-5'), model('codex-mini-latest')], {
        rate_multiplier: 0.5,
      }),
    ]
    const rows = buildVendorModels(groups).get('codex') ?? []
    expect(rows).toHaveLength(6)
    // 同一个模型的三张卡按倍率升序挨在一起，最便宜的在最前
    const gpt5 = rows.filter((row) => row.model.name === 'gpt-5')
    expect(gpt5.map((row) => row.rate)).toEqual([0.1, 0.3, 0.5])
    expect(gpt5.map((row) => row.group.name)).toEqual([
      'codex-官方0.1折',
      'codex-官方0.3折',
      'codex-官方0.5折',
    ])
  })

  it('14 个模型 × 3 个不同倍率 → 42 张卡（不再是 14 张）', () => {
    const names = Array.from({ length: 14 }, (_, i) => `gpt-5.${i}-codex`)
    const groups = [0.1, 0.3, 0.5].map((rate, index) =>
      group(index + 1, `codex-官方${rate}折`, names.map((name) => model(name)), {
        rate_multiplier: rate,
      }),
    )
    const rows = buildVendorModels(groups).get('codex') ?? []
    expect(rows).toHaveLength(42)
    expect(new Set(rows.map((row) => row.model.name)).size).toBe(14)
    expect(new Set(rows.map((row) => row.rate))).toEqual(new Set([0.1, 0.3, 0.5]))
  })

  it('同一个模型在两个分组里**倍率一样**也要出 2 张卡（两个渠道各自一条探测）', () => {
    const groups = [
      group(1, '先出现的', [model('gpt-5')], { rate_multiplier: 0.5 }),
      group(2, '后出现的', [model('gpt-5')], { rate_multiplier: 0.5 }),
    ]
    const rows = buildVendorModels(groups).get('codex') ?? []
    expect(rows).toHaveLength(2)
    // 同价时按分组 id 稳定排序，先出现的那个排前面
    expect(rows.map((row) => row.group.name)).toEqual(['先出现的', '后出现的'])
  })

  it('比的是**生效**倍率：模型级倍率也算进去（同组 0.01 覆盖成 0.03 就按 0.03 出一张）', () => {
    const groups = [
      // 分组倍率 1，但这个模型自己有 0.2 的模型级倍率 → 实际更便宜，卡片排前面。
      group(1, '模型级便宜', [model('gpt-5', { rate_multiplier: 0.2 })], { rate_multiplier: 1 }),
      group(2, '分组便宜', [model('gpt-5')], { rate_multiplier: 0.5 }),
    ]
    const rows = buildVendorModels(groups).get('codex') ?? []
    expect(rows.map((row) => row.rate)).toEqual([0.2, 0.5])
    expect(rows[0].group.name).toBe('模型级便宜')
  })

  it('倍率缺失 / NaN 的分组不会被评为「最便宜」，且排在最后', () => {
    const nanGroup = group(1, 'NaN 分组', [model('gpt-5')], { rate_multiplier: Number.NaN })
    const okGroup = group(2, '正常分组', [model('gpt-5')], { rate_multiplier: 2 })
    expect(buildVendorModels([nanGroup, okGroup]).get('codex')?.[0].group.name).toBe('正常分组')
    expect(buildVendorModels([okGroup, nanGroup]).get('codex')?.[0].group.name).toBe('正常分组')
    // NaN 那一档仍然单独成卡，但排在正常倍率后面（归一成无穷大）
    expect(
      buildVendorModels([okGroup, nanGroup])
        .get('codex')
        ?.map((row) => row.group.name)
    ).toEqual(['正常分组', 'NaN 分组'])
  })

  it('按厂商分档：每个厂商各自一组，认不出的进 other', () => {
    const groups = [
      group(1, 'codex', [model('gpt-5')]),
      group(2, 'Claude', [model('claude-opus-4-1')]),
      group(3, 'DeepSeek', [model('deepseek-chat')]),
      group(4, 'GLM', [model('glm-4.6')]),
      group(5, 'Gemini', [model('gemini-2.5-pro')]),
      group(6, 'Grok', [model('grok-4')]),
      group(7, 'Qwen', [model('qwen3-max')]),
      group(8, '其它', [model('o3-mini')]),
    ]
    const buckets = buildVendorModels(groups)
    expect([...buckets.keys()].sort()).toEqual(
      ['Claude', 'DeepSeek', 'GLM', 'Gemini', 'Grok', 'Qwen', 'codex', 'other'].sort(),
    )
    expect(buckets.get('other')?.[0].model.name).toBe('o3-mini')
    // platform 全是 openai，也不影响分档（正是不能看 platform 的原因）。
    expect(groups[1].platform).toBe('openai')
  })

  it('组内顺序按「发布时间由最近到往后」（模型名里的版本号降序，2026-12-10 主人要求）', () => {
    // 版本号大的排前面：gpt-6.2 > gpt-6 > gpt-5.6 > gpt-5.4
    const rows = buildVendorModels([
      group(1, 'codex', [model('gpt-5.4-mini'), model('gpt-6-luna'), model('gpt-6.2-sol'), model('gpt-5.6-terra')]),
    ]).get('codex') ?? []
    expect(rows.map((row) => row.model.name)).toEqual([
      'gpt-6.2-sol',
      'gpt-6-luna',
      'gpt-5.6-terra',
      'gpt-5.4-mini',
    ])
    // 价格改了也不许换位置（以前用官方输出价排序，改价就会重排）
    const pricey = model('gpt-5.4-mini')
    pricey.official_pricing = { input_price: 9e-5, output_price: 9e-4, cache_write_price: null, cache_read_price: null }
    const again = buildVendorModels([group(1, 'codex', [pricey, model('gpt-6.2-sol')])]).get('codex') ?? []
    expect(again.map((row) => row.model.name)).toEqual(['gpt-6.2-sol', 'gpt-5.4-mini'])
  })

  it('空输入不炸：null / 空分组 / 无名模型都返回空 Map', () => {
    expect(buildVendorModels(null).size).toBe(0)
    expect(buildVendorModels(undefined).size).toBe(0)
    expect(buildVendorModels([]).size).toBe(0)
    expect(buildVendorModels([group(1, '空分组', [])]).size).toBe(0)
    expect(buildVendorModels([group(1, '无名', [model('   ')])]).size).toBe(0)
  })
})

describe('buildVendorModels —— 底部「也支持该模型的分组」胶囊', () => {
  it('同一模型在 0.1 / 0.3 / 0.5 折三个分组里都有 → 三个都列上（含头部那个），按倍率升序', () => {
    // 三个分组刻意打乱顺序：证明胶囊不是「谁先来谁上榜」，真的在按倍率排。
    const groups = [
      group(1, 'codex-官方0.5折', [model('gpt-5')], { rate_multiplier: 0.5 }),
      group(2, 'codex-官方0.1折', [model('gpt-5')], { rate_multiplier: 0.1 }),
      group(3, 'codex-官方0.3折', [model('gpt-5')], { rate_multiplier: 0.3 }),
    ]
    const row = buildVendorModels(groups).get('codex')?.[0]
    // 头部（group / rate）还是最便宜的那份
    expect(row?.group.name).toBe('codex-官方0.1折')
    expect(row?.rate).toBe(0.1)
    // ⚠️ 主人 2026-11-24 16:2x：「渠道这里只要不是专属的都填到里面」。
    // 所以三个分组**全都**列，含卡片头部那个 0.1 折 —— 头部会重复出现一次，是有意为之。
    expect(row?.altGroups).toEqual([
      { name: 'codex-官方0.1折', ratio: 0.1 },
      { name: 'codex-官方0.3折', ratio: 0.3 },
      { name: 'codex-官方0.5折', ratio: 0.5 },
    ])
  })

  it('只有一个分组支持该模型 → 仍然有 1 枚胶囊（就是头部那个分组）', () => {
    // ⚠️ 这条断言在 2026-11-24 16:2x 被主人改过：旧规则下这里期望空数组（整块不显示），
    // 现在线上 Claude/DeepSeek/GLM/Gemini/Grok/Qwen 每家都只有 1 个分组，
    // 所以它们每题都会有这 1 枚（= 头部重复一次）。改回旧规则只需动 supportingGroupChipsOf 一处。
    const groups = [group(1, 'codex-官方0.3折', [model('gpt-5')], { rate_multiplier: 0.3 })]
    expect(buildVendorModels(groups).get('codex')?.[0].altGroups).toEqual([
      { name: 'codex-官方0.3折', ratio: 0.3 },
    ])
  })

  it('专属分组一律不进胶囊；全部只被专属分组支持时这一排为空', () => {
    const groups = [
      group(1, '公开分组', [model('gpt-5')], { rate_multiplier: 0.2 }),
      // 专属分组更便宜，所以它会被挑成卡片头部 —— 但绝不能在公开卡片上帮它打广告
      group(2, '某人专属', [model('gpt-5')], { rate_multiplier: 0.05, is_exclusive: true }),
    ]
    const row = buildVendorModels(groups).get('codex')?.[0]
    expect(row?.group.name).toBe('某人专属')
    expect(row?.altGroups).toEqual([{ name: '公开分组', ratio: 0.2 }])

    const onlyExclusive = [group(9, '全是专属', [model('gpt-5')], { is_exclusive: true })]
    expect(buildVendorModels(onlyExclusive).get('codex')?.[0].altGroups).toEqual([])
  })

  it('胶囊倍率用的是**生效**倍率（模型级 > 用户专属 > 分组统一），和挑最便宜那套同源', () => {
    const groups = [
      group(1, '便宜的', [model('gpt-5', { rate_multiplier: 0.2 })], { rate_multiplier: 1 }),
      group(2, '贵的', [model('gpt-5')], { rate_multiplier: 0.5, user_rate_multiplier: 0.4 }),
    ]
    const row = buildVendorModels(groups).get('codex')?.[0]
    expect(row?.group.name).toBe('便宜的')
    // 贵的那个分组自己带用户专属 0.4，胶囊写 0.4 而不是分组统一的 0.5；
    // 便宜的（0.2）是卡片头部那份，按新规则也一起列上，排在最前
    expect(row?.altGroups).toEqual([
      { name: '便宜的', ratio: 0.2 },
      { name: '贵的', ratio: 0.4 },
    ])
  })

  it('倍率是 NaN 的分组排在最后，不会把胶囊顺序搞乱', () => {
    const groups = [
      group(1, 'NaN 分组', [model('gpt-5')], { rate_multiplier: Number.NaN }),
      group(2, '正常分组', [model('gpt-5')], { rate_multiplier: 2 }),
      group(3, '便宜分组', [model('gpt-5')], { rate_multiplier: 1 }),
    ]
    const row = buildVendorModels(groups).get('codex')?.[0]
    expect(row?.group.name).toBe('便宜分组')
    expect(row?.altGroups.map((chip) => chip.name)).toEqual(['便宜分组', '正常分组', 'NaN 分组'])
  })
})

/**
 * 新契约（2026-11-24 主人追加）：每个模型上可能有后端算好的 supporting_groups ——
 * 「所有能把这个模型跑起来的分组」，**含只有账号、没挂渠道的月卡各档与「全部分组」**。
 * 那 4 个分组在 groups[].models 里根本不出现，前端自己推导永远推不出来，所以有就必须用它；
 * 它是后加的字段，后端没上线时是 undefined，这时必须回退（否则卡片底部整块消失）。
 */
describe('buildVendorModels —— 优先用后端的 supporting_groups，缺失才回退', () => {
  it('模型带了 supporting_groups：照它渲染，顺序就是后端给的顺序（前端不再自己排）', () => {
    const withGroups = model('gpt-5', {
      // 故意给一个**不是按倍率升序**的顺序（月卡倍率 1 排在最前）：
      // 前端原样保留 → 证明「顺序照后端给的」，没有在第二个地方又排一遍。
      supporting_groups: [
        { name: '月卡-引流-$10', rate_multiplier: 1, subscription: true },
        { name: 'codex-官方0.3折', rate_multiplier: 0.3, subscription: false },
        { name: '全部分组', rate_multiplier: 1, subscription: false },
      ],
    })
    const groups = [group(1, 'codex-官方0.3折', [withGroups], { rate_multiplier: 0.3 })]
    expect(buildVendorModels(groups).get('codex')?.[0].altGroups).toEqual([
      { name: '月卡-引流-$10', ratio: 1, subscription: true },
      { name: 'codex-官方0.3折', ratio: 0.3 },
      { name: '全部分组', ratio: 1 },
    ])
  })

  it('胶囊倍率取「这个模型在该分组的生效倍率」（逐模型倍率覆盖分组倍率时写覆盖后的值）', () => {
    /*
      2026-12-12 主人问「是不是数据相互覆盖了」的真正原因就在这里：
      gpt-6.2-astra 在「codex-官方0.1折」组的生效倍率是 0.03（逐模型倍率覆盖了分组统一 0.01），
      卡片头部写 0.03、底部胶囊却写 0.01x —— 同一张卡上两个价，看着就像「被覆盖了」。
      现在胶囊也按模型的生效倍率走；只有本地推不出来的分组（月卡/全部分组）才用后端给的倍率。
    */
    const withOverride = model('gpt-6.2-astra', {
      rate_multiplier: 0.03,
      supporting_groups: [
        { name: 'codex-官方0.1折', rate_multiplier: 0.01, subscription: false },
        { name: '全部分组', rate_multiplier: 1, subscription: false },
      ],
    })
    const groups = [group(10, 'codex-官方0.1折', [withOverride], { rate_multiplier: 0.01 })]
    const row = buildVendorModels(groups).get('codex')?.[0]
    expect(row?.rate).toBe(0.03)
    expect(row?.altGroups).toEqual([
      { name: 'codex-官方0.1折', ratio: 0.03 },
      { name: '全部分组', ratio: 1 },
    ])
  })

  it('字段缺失（后端还没上线）→ 回退到按分组出现记录推导，不是空白', () => {
    const groups = [
      group(1, 'codex-官方0.1折', [model('gpt-5')], { rate_multiplier: 0.1 }),
      group(2, 'codex-官方0.3折', [model('gpt-5')], { rate_multiplier: 0.3 }),
    ]
    // 老响应里没有 supporting_groups → 走回退，且按倍率升序、含头部那个（新规则）
    expect(buildVendorModels(groups).get('codex')?.[0].altGroups).toEqual([
      { name: 'codex-官方0.1折', ratio: 0.1 },
      { name: 'codex-官方0.3折', ratio: 0.3 },
    ])
  })

  it('给了个空数组也走回退：卡片头部那个分组必然支持它，空数组只可能是后端漏算', () => {
    const groups = [
      group(1, 'codex-官方0.3折', [model('gpt-5', { supporting_groups: [] })], {
        rate_multiplier: 0.3,
      }),
    ]
    expect(buildVendorModels(groups).get('codex')?.[0].altGroups).toEqual([
      { name: 'codex-官方0.3折', ratio: 0.3 },
    ])
  })

  it('回退路径也能认出订阅型分组（subscription_type=subscription → 带「月卡」标记）', () => {
    const groups = [
      group(1, '月卡-主力-$50', [model('gpt-5')], {
        subscription_type: 'subscription',
        rate_multiplier: 1,
      }),
      group(2, 'codex-官方0.3折', [model('gpt-5')], { rate_multiplier: 0.3 }),
    ]
    const row = buildVendorModels(groups).get('codex')?.[0]
    // 头部仍取最便宜的那份（0.3 折），月卡排在它后面
    expect(row?.group.name).toBe('codex-官方0.3折')
    expect(row?.altGroups).toEqual([
      { name: 'codex-官方0.3折', ratio: 0.3 },
      { name: '月卡-主力-$50', ratio: 1, subscription: true },
    ])
  })
})

/**
 * 生图模型先不出卡（主人 2026-11-24：「生图的先不展示」）。
 *
 * 线上 codex 组一共 19 个模型：14 个文字 + 5 个 gpt-image-*。
 * 这条规则只落在 **Pro 页的卡片流**（buildVendorModels 是 Pro 页专用），
 * 普通模型广场页照旧按接口原样列出它们。
 */
describe('Pro 页先不出生图模型的卡（gpt-image-* / 按图片计费）', () => {
  it('isProHiddenModel：前缀 gpt-image- 与 billing_mode=image 都算生图，大小写/空格不敏感', () => {
    expect(isProHiddenModel(model('gpt-image-2'))).toBe(true)
    expect(isProHiddenModel(model(' GPT-Image-2.6-flare '))).toBe(true)
    const imageBilled = model('nano-banana')
    imageBilled.pricing = { ...imageBilled.pricing!, billing_mode: 'image' }
    expect(isProHiddenModel(imageBilled)).toBe(true)
    // 文字模型一个都不受影响
    expect(isProHiddenModel(model('gpt-5.1-codex'))).toBe(false)
    expect(isProHiddenModel(model('claude-opus-4-1'))).toBe(false)
    expect(isProHiddenModel(null)).toBe(false)
    expect(isProHiddenModel(undefined)).toBe(false)
  })

  it('codex 的 19 个（14 文字 + 5 生图）→ Pro 页只出 14 行，文字模型一个都没误伤', () => {
    const text = Array.from({ length: 14 }, (_, i) => `gpt-5.${i}-codex`)
    const images = [
      'gpt-image-2',
      'gpt-image-2.5-flare',
      'gpt-image-2.5-sunburst',
      'gpt-image-2.6-flare',
      'gpt-image-2.6-sunburst',
    ]
    const rows =
      buildVendorModels([
        group(1, 'codex-官方0.5折', [...text, ...images].map((name) => model(name))),
      ]).get('codex') ?? []
    expect(rows).toHaveLength(14)
    expect(rows.some((row) => row.model.name.startsWith('gpt-image-'))).toBe(false)
    expect(text.every((name) => rows.some((row) => row.model.name === name))).toBe(true)
  })

  it('整档都是生图模型 → 那一档直接不出现（不造「点了什么都没有」的空按钮）', () => {
    const buckets = buildVendorModels([
      group(1, '1K生图', ['gpt-image-2', 'gpt-image-2.5-flare'].map((name) => model(name))),
    ])
    expect(buckets.get('codex')).toBeUndefined()
    expect(buckets.size).toBe(0)
  })

  it('按图片计费但名字不叫 gpt-image-* 的也挡掉；按次计费的仍照常出卡', () => {
    const imageBilled = model('draw-x')
    imageBilled.pricing = { ...imageBilled.pricing!, billing_mode: 'image' }
    const perRequest = model('gpt-5')
    perRequest.pricing = { ...perRequest.pricing!, billing_mode: 'per_request' }
    const rows = buildVendorModels([group(1, 'codex-官方0.5折', [imageBilled, perRequest])]).get('codex') ?? []
    expect(rows.map((row) => row.model.name)).toEqual(['gpt-5'])
  })
})

/**
 * 「生图」页签与发布时间排序（2026-12-10 主人要求）。
 *
 * 两条合同：
 *  1. 生图模型（gpt-image-* 或 billing_mode=image）从 7 个厂商格里挪到「生图」那一格，
 *     不是丢掉、也不是同时出现在两处；
 *  2. 卡片顺序按发布时间由最近到往后 —— 落到代码上就是模型名里的版本号降序，
 *     且**价格怎么变都不许换位置**（位置要固定）。
 */
describe('buildImageModels / 发布时间排序', () => {
  function imageModel(name: string): PlazaModel {
    const base = model(name)
    return {
      ...base,
      pricing: {
        ...(base.pricing as NonNullable<PlazaModel['pricing']>),
        billing_mode: 'image'
      }
    }
  }

  it('生图模型只出现在「生图」那一档，7 个厂商格里没有它们', () => {
    const groups = [
      group(1, 'codex-官方0.1折', [model('gpt-6.2-sol'), imageModel('gpt-image-2.5-flare')]),
      group(2, 'Gemini-官方', [model('gemini-4-argon')]),
    ]
    const vendors = buildVendorModels(groups)
    expect(vendors.get('codex')?.map((row) => row.model.name)).toEqual(['gpt-6.2-sol'])
    expect(vendors.get('Gemini')?.map((row) => row.model.name)).toEqual(['gemini-4-argon'])

    const images = buildImageModels(groups)
    expect(images.map((row) => row.model.name)).toEqual(['gpt-image-2.5-flare'])
    // 归到哪家厂商只影响底部胶囊口径，不影响它出现在「生图」页签
    expect(images[0].vendor).toBe('codex')
  })

  it('生图模型自己也按版本号排序：2.6 在 2.5 前面', () => {
    const groups = [
      group(1, '生图', [imageModel('gpt-image-2.5-sunburst'), imageModel('gpt-image-2.6-flare')]),
    ]
    expect(buildImageModels(groups).map((row) => row.model.name)).toEqual([
      'gpt-image-2.6-flare',
      'gpt-image-2.5-sunburst',
    ])
  })

  it('同一生图模型在多个分组里：只留最便宜那份，底部胶囊照样列全', () => {
    const cheapModel = imageModel('gpt-image-2.6-flare')
    const groups = [
      group(1, '生图-0.5折', [cheapModel], { rate_multiplier: 0.5 }),
      group(2, '生图-0.1折', [imageModel('gpt-image-2.6-flare')], { rate_multiplier: 0.1 }),
    ]
    const rows = buildImageModels(groups)
    expect(rows).toHaveLength(1)
    expect(rows[0].rate).toBeCloseTo(0.1, 6)
    expect(rows[0].altGroups.map((chip) => chip.name)).toEqual(['生图-0.1折', '生图-0.5折'])
  })

  it('没有任何生图模型时返回空数组（页签也就不出现）', () => {
    expect(buildImageModels(null)).toEqual([])
    expect(buildImageModels([group(1, 'codex', [model('gpt-6.2-sol')])])).toEqual([])
  })
})