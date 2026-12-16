import { describe, expect, it } from 'vitest'

import {
  HEALTHY_MIN_SUCCESS_RATE,
  WARNING_MIN_SUCCESS_RATE,
} from '@/components/admin/channel/health'
import { toModelHealthBarModel } from '../modelProbePayload'

// 这个映射决定「健康条画成什么颜色、多长」，是同一套界面统一颜色的唯一入口。
// 阈值不在这里重新定义 —— 断言直接引用 channel/health.ts 的常量，
// 这样以后主人说「95 太严了」改成 90 时，这些用例跟着自动校准，不会变成假绿。

describe('toModelHealthBarModel', () => {
  it('treats a healthy recent status with an all-success window as green', () => {
    const result = toModelHealthBarModel({
      status: 'operational',
      success_rate: 100,
      sample_count: 1440,
    })
    expect(result).toEqual({ level: 'healthy', successRate: 100 })
  })

  it('turns degraded into warning even when the success rate is high', () => {
    // 最近一次探活是降级 → 取更差的那档，不能因为窗口 99% 就报绿
    const result = toModelHealthBarModel({
      status: 'degraded',
      success_rate: 99,
      sample_count: 500,
    })
    expect(result.level).toBe('warning')
    expect(result.successRate).toBe(99)
  })

  it('turns a failed recent status into critical', () => {
    const result = toModelHealthBarModel({
      status: 'failed',
      success_rate: 12,
      sample_count: 88,
    })
    expect(result.level).toBe('critical')
  })

  it('drops to critical when only the success rate is bad', () => {
    // 状态还写着 operational，但窗口成功率已经跌破告警线 —— 该红就得红
    const result = toModelHealthBarModel({
      status: 'operational',
      success_rate: WARNING_MIN_SUCCESS_RATE - 1,
      sample_count: 200,
    })
    expect(result.level).toBe('critical')
  })

  it('sits right on the healthy boundary correctly', () => {
    // 边界值单独钉一下：正好等于阈值算健康，差 0.1 就不算
    expect(toModelHealthBarModel({
      status: '', success_rate: HEALTHY_MIN_SUCCESS_RATE, sample_count: 10,
    }).level).toBe('healthy')
    expect(toModelHealthBarModel({
      status: '', success_rate: HEALTHY_MIN_SUCCESS_RATE - 0.1, sample_count: 10,
    }).level).toBe('warning')
  })

  // ---- unknown 这一档是重点：判错就会「满屏飘红」 ----

  it('is unknown when the model has never been sampled', () => {
    // 后端对未采集的模型给的是 success_rate 0 + sample_count 0。
    // 若照原样算，会被判成 critical，刚建的渠道看着像全挂了 —— 实际只是没数据。
    const result = toModelHealthBarModel({
      status: '',
      success_rate: 0,
      sample_count: 0,
    })
    expect(result).toEqual({ level: 'unknown', successRate: null })
  })

  it('is unknown (not 0%) when success rate is null but status is operational', () => {
    // 老接口没有 success_rate 这一列时是 null，同样不能画成 0% 的红条
    const result = toModelHealthBarModel({
      status: 'operational',
      success_rate: null,
      sample_count: 0,
    })
    expect(result.level).toBe('unknown')
    expect(result.successRate).toBeNull()
  })

  it('never reports a sample-backed rate when sample count is zero', () => {
    // 有「成功率」但样本数是 0 是自相矛盾的数据，以样本数为准（宁可显示未知）
    const result = toModelHealthBarModel({
      status: '',
      success_rate: 87.5,
      sample_count: 0,
    })
    expect(result.successRate).toBeNull()
    expect(result.level).toBe('unknown')
  })
})
