import { describe, expect, it } from 'vitest'
import { formatScaled } from '@/utils/pricing'
import type { PlazaModel } from '@/api/modelPlaza'
import {
  PER_MILLION,
  billingModeLabelKey,
  sortIntervals,
  sortPlazaModels,
  tierSummary,
  timePricingSummary,
  toOfficialPriceTier,
  toPriceTier,
  type TokenPriceSource
} from '../priceTier'

/**
 * 价格映射单测。
 *
 * 这一组的核心只有一句话：**换算口径必须和 PlazaModelPricingTable 一模一样**。
 * 所以每个用例都把表格那套 formatScaled(单价 × 倍率, 1_000_000, 2) 的结果写进断言里，
 * 谁哪天在卡片这边「顺手换个单位」，这里会先红。
 */

const NULLS = { input: null, cacheWrite: null, cacheWrite12h: null, cacheRead: null, output: null }

function source(overrides: Partial<TokenPriceSource> = {}): TokenPriceSource {
  return {
    input_price: null,
    output_price: null,
    cache_write_price: null,
    cache_write_1h_price: null,
    cache_read_price: null,
    intervals: [],
    ...overrides
  }
}

function interval(min: number, max: number | null, input: number | null, output: number | null) {
  return {
    min_tokens: min,
    max_tokens: max,
    tier_label: '',
    input_price: input,
    output_price: output,
    cache_write_price: null,
    cache_read_price: null,
    per_request_price: null
  }
}

describe('priceTier 单价换算', () => {
  it('per token → per 1M tokens：×1_000_000（表格同一个数）', () => {
    // 表格里就是 formatScaled(3e-6, 1_000_000, 2) = '$3.00'
    expect(formatScaled(3e-6, PER_MILLION, 2)).toBe('$3.00')

    const tier = toPriceTier(
      source({
        input_price: 3e-6,
        output_price: 1.5e-5,
        cache_write_price: 3.75e-6,
        cache_write_1h_price: 7.5e-6,
        cache_read_price: 3e-7
      })
    )
    expect(tier.input).toBeCloseTo(3, 10)
    expect(tier.output).toBeCloseTo(15, 10)
    expect(tier.cacheWrite).toBeCloseTo(3.75, 10)
    // 卡片第三格「缓存创建 12h」= 后端的 1h 缓存写入
    expect(tier.cacheWrite12h).toBeCloseTo(7.5, 10)
    expect(tier.cacheRead).toBeCloseTo(0.3, 10)
  })

  it('实付价乘本条生效倍率，官方价不乘', () => {
    const src = source({ input_price: 3e-6, output_price: 1.5e-5 })
    // 表格实付列 = formatScaled(3e-6 × 0.5, 1_000_000, 2) = '$1.50'
    expect(formatScaled(3e-6 * 0.5, PER_MILLION, 2)).toBe('$1.50')
    expect(toPriceTier(src, 0.5).input).toBeCloseTo(1.5, 10)
    expect(toOfficialPriceTier(src).input).toBeCloseTo(3, 10)
  })

  it('null 保持 null（界面显示「—」，绝不能变成 $0）', () => {
    expect(toPriceTier(source())).toEqual(NULLS)
    expect(toOfficialPriceTier(source())).toEqual(NULLS)
  })

  it('整个价格对象缺失（老后端 / 无官方目录）也全是 null，不炸', () => {
    expect(toPriceTier(null)).toEqual(NULLS)
    expect(toPriceTier(undefined)).toEqual(NULLS)
    expect(toOfficialPriceTier(null)).toEqual(NULLS)
  })

  it('缺 1h 缓存写入时不拿 5m 的价顶（宁可显示「—」）', () => {
    const tier = toPriceTier(source({ cache_write_price: 3.75e-6, cache_write_1h_price: null }))
    expect(tier.cacheWrite).toBeCloseTo(3.75, 10)
    expect(tier.cacheWrite12h).toBeNull()
  })
})

describe('priceTier 多档（intervals）', () => {
  it('多档取首档，而且按 min_tokens 升序取（不认数组顺序）', () => {
    const src = source({
      intervals: [interval(272000, null, 1e-5, 6e-5), interval(0, 272000, 5e-6, 3e-5)]
    })
    const tier = toPriceTier(src)
    // 首档 = min_tokens 最小的那档：5e-6 × 1M = $5
    expect(tier.input).toBeCloseTo(5, 10)
    expect(tier.output).toBeCloseTo(30, 10)
  })

  it('档位只写倍率、不写绝对价时，按表格口径用基础价补齐', () => {
    const src = source({
      input_price: 3e-6,
      intervals: [
        { ...interval(0, null, null, null), input_multiplier: 2 }
      ]
    })
    // 表格同一个 resolveIntervalPrices：3e-6 × 2 = 6e-6 → ×1M = $6
    expect(toPriceTier(src).input).toBeCloseTo(6, 10)
  })

  it('官方阶梯取首档原值（表格官方列就是这么显示的，不补价）', () => {
    const src = source({
      input_price: 3e-6,
      intervals: [interval(0, 272000, null, null)]
    })
    expect(toOfficialPriceTier(src).input).toBeNull()
  })

  it('sortIntervals 按 min_tokens 升序', () => {
    const list = sortIntervals([interval(300000, null, 1, 1), interval(0, 300000, 2, 2)])
    expect(list.map((iv) => iv.min_tokens)).toEqual([0, 300000])
    expect(sortIntervals(undefined)).toEqual([])
  })

  it('tierSummary：≥2 档才返回，文案带阈值和 per 1M 实付价', () => {
    const src = source({
      intervals: [interval(0, 272000, 5e-6, 3e-5), interval(272000, null, 1e-5, 6e-5)]
    })
    const summary = tierSummary(src, 0.5)
    expect(summary?.count).toBe(2)
    expect(summary?.hint).toContain('≤272K')
    // 5e-6 × 0.5 × 1M = $2.50（formatScaled 保底两位小数，和表格一致）
    expect(summary?.hint).toContain('$2.50')
    expect(summary?.hint).toContain('$5.00')
    // 只有一档 / 没有档位 → 不挂胶囊
    expect(tierSummary(source({ intervals: [interval(0, null, 5e-6, 3e-5)] }))).toBeNull()
    expect(tierSummary(source())).toBeNull()
    expect(tierSummary(null)).toBeNull()
  })
})

describe('priceTier 计费方式与分时倍率（Pro 页卡片胶囊）', () => {
  /**
   * 为什么这两条要单独钉：
   * 卡片那五个价目格只认 token 单价，按次 / 按图的模型上格子全是「—」；
   * 分时倍率在价格表里是「每段单独一行」，切到卡片后只剩标准档那一个价。
   * 所以卡片必须挂两枚胶囊说明「不是没价」「还有分时价」，这两枚胶囊的判据就在这里。
   */
  it('billingModeLabelKey：token 不挂胶囊，按图 / 按次各有文案（与价格表同一套 key）', () => {
    expect(billingModeLabelKey('token')).toBeNull()
    expect(billingModeLabelKey('image')).toBe('modelPlaza.table.perImage')
    expect(billingModeLabelKey('per_request')).toBe('modelPlaza.table.perRequest')
    // video 走「按次」口径（和价格表 billingModeLabel 同款兜底），不另造词
    expect(billingModeLabelKey('video')).toBe('modelPlaza.table.perRequest')
  })

  it('timePricingSummary：没配分时倍率返回 null，配了就给出段数与时段明细', () => {
    expect(timePricingSummary(null)).toBeNull()
    expect(timePricingSummary({} as PlazaModel)).toBeNull()

    const model = {
      name: 'gpt-5',
      platform: 'openai',
      pricing: null,
      official_pricing: null,
      time_pricing: {
        timezone: 'Asia/Shanghai',
        periods: [
          { start_time: '00:30:00', end_time: '08:30:00', multiplier: 0.5 },
          { start_time: '20:00:00', end_time: '23:00:00', multiplier: 1.5 }
        ]
      }
    } as PlazaModel

    const summary = timePricingSummary(model)
    expect(summary?.count).toBe(2)
    // 整分钟的 HH:mm:ss 省略秒（和价格表 formatTimeWindow 同款）
    expect(summary?.hint).toContain('00:30–08:30 ×0.5')
    expect(summary?.hint).toContain('20:00–23:00 ×1.5')
    // 仅工作日生效时必须在明细里点名，否则用户会以为周末也有这个价
    expect(timePricingSummary({ ...model, time_pricing: { ...model.time_pricing!, weekdays_only: true } })?.hint)
      .toContain('仅周一至周五')
  })
})

describe('priceTier 排序', () => {
  function model(name: string, officialOutput: number | null, billingMode = 'token'): PlazaModel {
    const pricing = {
      billing_mode: billingMode,
      input_price: 1e-6,
      output_price: 1e-6,
      cache_write_price: null,
      cache_read_price: null,
      image_input_price: null,
      image_output_price: null,
      per_request_price: null,
      intervals: []
    } as PlazaModel['pricing']
    return {
      name,
      platform: 'openai',
      pricing,
      official_pricing: officialOutput == null
        ? null
        : { input_price: 1e-6, output_price: officialOutput, cache_write_price: null, cache_read_price: null }
    }
  }

  it('token 计费在前、官方输出价高的在前、同价按名称降序（和价格表同款）', () => {
    const sorted = sortPlazaModels([
      model('b-image', 1e-5, 'image'),
      model('a-cheap', 1e-6),
      model('c-no-official', null),
      model('b-expensive', 9e-5)
    ])
    expect(sorted.map((m) => m.name)).toEqual(['b-expensive', 'a-cheap', 'c-no-official', 'b-image'])
  })
})
