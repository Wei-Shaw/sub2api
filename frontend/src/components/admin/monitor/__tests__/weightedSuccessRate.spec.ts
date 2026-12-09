import { describe, expect, it } from 'vitest'

import {
  HEALTHY_MIN_SUCCESS_RATE,
  WARNING_MIN_SUCCESS_RATE,
} from '@/components/admin/channel/health'
import { hasProbeSamples, toChannelHealthBarModel, weightedSuccessRate } from '../modelProbePayload'

// 渠道健康条上的那个数字，是从十几个模型里「按样本数加权」算出来的。
// 这行小字是主人一眼判断整条渠道好坏的依据，算错了他会直接去查线上 —— 所以钉死。

describe('hasProbeSamples', () => {
  it('treats the backend「从没探过」shape (0% + 0 samples) as no data', () => {
    // 这是后端真实回的形状：未采集的模型给的是 0，不是 null。
    // 界面上「未采集」和「全挂了」就差在这一处判断上。
    expect(hasProbeSamples({ success_rate: 0, sample_count: 0 })).toBe(false)
  })

  it('accepts a real 0% when there are samples behind it', () => {
    // 探了 41 次全失败，是「真的挂了」，不能跟未采集混为一谈
    expect(hasProbeSamples({ success_rate: 0, sample_count: 41 })).toBe(true)
  })

  it('rejects a missing rate even when samples exist', () => {
    expect(hasProbeSamples({ success_rate: null, sample_count: 120 })).toBe(false)
  })
})

describe('weightedSuccessRate', () => {
  it('weights each model by its sample count instead of averaging models equally', () => {
    // 算术平均会得到 (100 + 0) / 2 = 50，看着像渠道挂了一半；
    // 但实际上那个 0% 的模型只探过 2 次，渠道整体是 99.9%。
    const rate = weightedSuccessRate([
      { success_rate: 100, sample_count: 2000 },
      { success_rate: 0, sample_count: 2 },
    ])
    expect(rate).toBe(99.9)
  })

  it('sums samples across every model with data', () => {
    // (99.8×1440 + 91.2×900) ÷ 2340 = 96.4923… → 保留 1 位小数
    const rate = weightedSuccessRate([
      { success_rate: 99.8, sample_count: 1440 },
      { success_rate: 91.2, sample_count: 900 },
    ])
    expect(rate).toBe(96.5)
  })

  it('ignores models that were never sampled instead of counting them as 0%', () => {
    // 刚建的渠道里，未采集的模型后端会给 success_rate = 0 + sample_count = 0。
    // 把它当 0% 混进加权，一条全绿的渠道会被染成黄色。
    const rate = weightedSuccessRate([
      { success_rate: 99.9, sample_count: 1000 },
      { success_rate: 0, sample_count: 0 },
      { success_rate: null, sample_count: 0 },
    ])
    expect(rate).toBe(99.9)
  })

  it('returns null when no model has any sample', () => {
    // null 一路传到健康条就是灰虚线 + 「未采集」，绝不能退化成 0。
    expect(weightedSuccessRate([
      { success_rate: null, sample_count: 0 },
      { success_rate: 0, sample_count: 0 },
    ])).toBeNull()
    expect(weightedSuccessRate([])).toBeNull()
  })

  it('returns null for a sample-backed model whose rate is missing', () => {
    // 有样本数、却没有成功率，是自相矛盾的数据：宁可不给结论，也不要编一个数字出来
    expect(weightedSuccessRate([{ success_rate: null, sample_count: 120 }])).toBeNull()
  })
})

describe('toChannelHealthBarModel', () => {
  it('reports unknown with no rate when nothing was sampled', () => {
    // 界面要区分「还没采到」和「真的挂了」：这一档必须落在 unknown（灰虚线）
    expect(toChannelHealthBarModel([{ success_rate: null, sample_count: 0 }])).toEqual({
      level: 'unknown',
      successRate: null,
    })
  })

  it('uses the same 95 / 80 thresholds as the per-model bar', () => {
    // 阈值不在这里重定义，直接引用 channel/health.ts 的常量：
    // 以后主人说「95 太严」改成 90，这些用例跟着走，不会变成假绿。
    const samples = 100
    expect(toChannelHealthBarModel([
      { success_rate: HEALTHY_MIN_SUCCESS_RATE, sample_count: samples },
    ]).level).toBe('healthy')
    expect(toChannelHealthBarModel([
      { success_rate: WARNING_MIN_SUCCESS_RATE, sample_count: samples },
    ]).level).toBe('warning')
    expect(toChannelHealthBarModel([
      { success_rate: WARNING_MIN_SUCCESS_RATE - 1, sample_count: samples },
    ]).level).toBe('critical')
  })

  it('keeps the weighted rate on the bar so the number matches the color', () => {
    const model = toChannelHealthBarModel([
      { success_rate: 99.8, sample_count: 1440 },
      { success_rate: 12, sample_count: 88 },
    ])
    // (99.8×1440 + 12×88) ÷ 1528 = 94.743… → 94.7（第七档：不到 95 就是黄条）
    expect(model.successRate).toBe(94.7)
    expect(model.level).toBe('warning')
  })
})
