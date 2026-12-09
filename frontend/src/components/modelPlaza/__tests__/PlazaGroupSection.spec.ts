import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import PlazaGroupSection from '../PlazaGroupSection.vue'
import type {
  ModelPlazaGroup,
  PlazaChannelHealthState,
  PlazaModel,
  PlazaModelChannelHealth
} from '@/api/modelPlaza'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    // 插值参数也带上：不带的话「高峰窗口描述有没有算对」这条就测不出来了。
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}${JSON.stringify(params)}` : key
    })
  }
})

/**
 * useAppStore 的假实现。
 * 用 vi.hoisted：vi.mock 的工厂会被提升到文件最上面执行，直接引用下面声明的常量会踩 TDZ；
 * 而且做成一个可变对象，每个用例才能单独换 cachedPublicSettings（健康条总开关就藏在里面）。
 */
const appStoreMock = vi.hoisted(() => ({
  cachedPublicSettings: null as null | Record<string, unknown>
}))

vi.mock('@/stores/app', () => ({ useAppStore: () => appStoreMock }))

/** 一个 token 计费模型；价格按 per token 给（接口就是这个口径）。 */
function tokenModel(overrides: Partial<PlazaModel> = {}): PlazaModel {
  return {
    name: 'gpt-5.6-sol',
    platform: 'openai',
    pricing: {
      billing_mode: 'token',
      input_price: 5e-6,
      output_price: 3e-5,
      cache_write_price: null,
      cache_write_1h_price: null,
      cache_read_price: null,
      image_input_price: null,
      image_output_price: null,
      per_request_price: null,
      intervals: []
    },
    official_pricing: {
      input_price: 5e-6,
      output_price: 3e-5,
      cache_write_price: null,
      cache_write_1h_price: null,
      cache_read_price: null,
      intervals: []
    },
    ...overrides
  }
}

function ladderModel(tiers: number): PlazaModel {
  const intervals = Array.from({ length: tiers }, (_, i) => ({
    min_tokens: i * 272000,
    max_tokens: i === tiers - 1 ? null : (i + 1) * 272000,
    tier_label: '',
    input_price: 5e-6,
    output_price: 3e-5,
    cache_write_price: null,
    cache_read_price: null,
    per_request_price: null
  }))
  return {
    name: 'gpt-5.6-sol',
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
      intervals: []
    },
    official_pricing: {
      input_price: 5e-6,
      output_price: 3e-5,
      cache_write_price: null,
      cache_read_price: null,
      intervals
    }
  }
}

function health(state: PlazaChannelHealthState, successRate: number | null, samples = 96): PlazaModelChannelHealth {
  return {
    state,
    success_rate: successRate,
    sample_count: samples,
    checked_at: '2026-11-24T02:00:00Z',
    channel_name: 'openai-主力',
    upstream: 'api.openai.com'
  }
}

function group(overrides: Partial<ModelPlazaGroup> = {}): ModelPlazaGroup {
  return {
    id: 1,
    name: 'g',
    description: '',
    platform: 'openai',
    subscription_type: 'standard',
    rate_multiplier: 1,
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
    models: [ladderModel(2)],
    ...overrides
  }
}

function mountSection(g: ModelPlazaGroup) {
  return mount(PlazaGroupSection, {
    props: { group: g },
    global: {
      stubs: {
        GroupBadge: true,
        Icon: true
      }
    }
  })
}

const NOTE = 'modelPlaza.detail.longContextDisabledNote'

// 线上默认：开关关着、后端连 channel_health 都不返回。
beforeEach(() => {
  appStoreMock.cachedPublicSettings = null
})

describe('PlazaGroupSection 长上下文说明', () => {
  it('分组关闭阶梯且组内有官方阶梯模型时显示说明', () => {
    const wrapper = mountSection(group({ long_context_pricing_enabled: false }))
    expect(wrapper.text()).toContain(NOTE)
  })

  it('分组开启阶梯时不显示', () => {
    const wrapper = mountSection(group({ long_context_pricing_enabled: true }))
    expect(wrapper.text()).not.toContain(NOTE)
  })

  it('分组关闭但没有官方阶梯模型时不显示', () => {
    const wrapper = mountSection(
      group({ long_context_pricing_enabled: false, models: [ladderModel(1)] })
    )
    expect(wrapper.text()).not.toContain(NOTE)
  })

  it('旧后端缺少开关字段时不显示', () => {
    const g = group()
    delete (g as Partial<ModelPlazaGroup>).long_context_pricing_enabled
    const wrapper = mountSection(g)
    expect(wrapper.text()).not.toContain(NOTE)
  })
})

describe('PlazaGroupSection 高峰配置传递', () => {
  // 表格形态下这两条断言的是「窗口描述传给了 PlazaModelPricingTable」。
  // 分组区改成卡片流、表格不再出现在广场页之后，等价的保证是：
  // 算好的窗口描述必须出现在分组 header 的高峰说明里（分组头还在，说明也还在）。
  it('分组启用高峰时，算好的窗口描述出现在分组说明里', () => {
    const wrapper = mountSection(
      group({
        subscription_type: 'subscription',
        peak_rate_enabled: true,
        peak_start: '14:00',
        peak_end: '18:00',
        peak_rate_multiplier: 1.5
      })
    )
    // appStore mock 无 server_utc_offset，窗口描述不带时区标注
    const text = wrapper.text()
    expect(text).toContain('modelPlaza.detail.peakNote')
    expect(text).toContain('14:00-18:00 ×1.5')
  })

  it('分组未启用高峰时没有高峰说明', () => {
    const wrapper = mountSection(group())
    expect(wrapper.text()).not.toContain('modelPlaza.detail.peakNote')
  })
})

describe('PlazaGroupSection 卡片流与价格映射', () => {
  it('每个模型一张卡，广场页不再画价格表', () => {
    const wrapper = mountSection(
      group({
        models: [
          tokenModel({ name: 'gpt-5.6-sol' }),
          tokenModel({ name: 'gpt-5.6-terra' }),
          tokenModel({ name: 'gpt-5.6-luna' })
        ]
      })
    )
    expect(wrapper.findAll('[data-testid="model-price-card"]')).toHaveLength(3)
    expect(wrapper.find('.plaza-pricing-table').exists()).toBe(false)
  })

  it('价格映射：per token → per 1M，本站价再乘本条倍率（和价格表同口径）', () => {
    // 接口给的是 per token：输入 3e-6、输出 1.5e-5；本条生效倍率 0.5。
    // 表格口径：实付 = 单价 × 倍率 × 1_000_000 → 本站输入 $1.5 / 输出 $7.5；
    //          官方 = 单价 × 1_000_000          → $3 / $15。
    const base = tokenModel()
    const m = tokenModel({
      rate_multiplier: 0.5,
      pricing: { ...base.pricing!, input_price: 3e-6, output_price: 1.5e-5 },
      official_pricing: { ...base.official_pricing!, input_price: 3e-6, output_price: 1.5e-5 }
    })
    const wrapper = mountSection(group({ models: [m] }))
    expect(wrapper.get('[data-testid="price-ours-input"]').text()).toBe('$1.5')
    expect(wrapper.get('[data-testid="price-ours-output"]').text()).toBe('$7.5')
    expect(wrapper.get('[data-testid="price-official-input"]').text()).toBe('$3')
    expect(wrapper.get('[data-testid="price-official-output"]').text()).toBe('$15')
    // 倍率由卡片按「本站输入 ÷ 官方输入」自己算：1.5 ÷ 3 = 0.5x
    expect(wrapper.get('[data-testid="model-ratio"]').text()).toBe('0.5x')
  })

  it('价格为空显示「—」，绝不显示 $0', () => {
    const base = tokenModel()
    const m = tokenModel({
      pricing: { ...base.pricing!, input_price: null, output_price: null },
      official_pricing: null
    })
    const wrapper = mountSection(group({ models: [m] }))
    expect(wrapper.get('[data-testid="price-ours-input"]').text()).toBe('—')
    expect(wrapper.get('[data-testid="price-official-input"]').text()).toBe('—')
    expect(wrapper.text()).not.toContain('$0')
  })

  it('多档模型：只摆首档单价，并用小胶囊说明「共 N 档」（悬停给全表）', () => {
    const base = tokenModel()
    const m = tokenModel({
      pricing: {
        ...base.pricing!,
        intervals: [
          {
            min_tokens: 0,
            max_tokens: 272000,
            tier_label: '',
            input_price: 5e-6,
            output_price: 3e-5,
            cache_write_price: null,
            cache_read_price: null,
            per_request_price: null
          },
          {
            min_tokens: 272000,
            max_tokens: null,
            tier_label: '',
            input_price: 1e-5,
            output_price: 6e-5,
            cache_write_price: null,
            cache_read_price: null,
            per_request_price: null
          }
        ]
      }
    })
    const wrapper = mountSection(group({ models: [m] }))
    // 首档 5e-6 × 1M = $5（表格同一个换算）
    expect(wrapper.get('[data-testid="price-ours-input"]').text()).toBe('$5')
    const chip = wrapper.get('[data-testid="tier-count-chip"]')
    expect(chip.text()).toBe('共 2 档 · 按上下文长度')
    expect(chip.attributes('title')).toContain('≤272K')
    expect(chip.attributes('title')).toContain('$5.00')
    expect(chip.attributes('title')).toContain('$10.00')
  })

  it('只有一档时不挂小胶囊', () => {
    const wrapper = mountSection(group({ models: [ladderModel(1)] }))
    expect(wrapper.find('[data-testid="tier-count-chip"]').exists()).toBe(false)
  })

  it('按图计费的档位不是「上下文长度档」：不挂小胶囊', () => {
    const base = tokenModel()
    const m = tokenModel({
      pricing: {
        ...base.pricing!,
        billing_mode: 'image',
        intervals: [
          {
            min_tokens: 0,
            max_tokens: null,
            tier_label: '1K',
            input_price: null,
            output_price: null,
            cache_write_price: null,
            cache_read_price: null,
            per_request_price: 0.02
          },
          {
            min_tokens: 1,
            max_tokens: null,
            tier_label: '2K',
            input_price: null,
            output_price: null,
            cache_write_price: null,
            cache_read_price: null,
            per_request_price: 0.04
          }
        ]
      }
    })
    const wrapper = mountSection(group({ models: [m] }))
    expect(wrapper.find('[data-testid="tier-count-chip"]').exists()).toBe(false)
  })
})

describe('PlazaGroupSection 渠道健康开关', () => {
  it('开关关着：模型带 channel_health 也不渲染健康条，也不写「未采集」', () => {
    appStoreMock.cachedPublicSettings = { model_plaza_channel_health_enabled: false }
    const wrapper = mountSection(
      group({ models: [tokenModel({ channel_health: health('healthy', 99.2) })] })
    )
    expect(wrapper.find('[data-testid="model-health-bar"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('未采集')
    expect(wrapper.text()).not.toContain('渠道健康')
  })

  it('开关开着 + 有 channel_health：渲染健康条、成功率与近 7 天窗口', () => {
    appStoreMock.cachedPublicSettings = { model_plaza_channel_health_enabled: true }
    const wrapper = mountSection(
      group({ models: [tokenModel({ channel_health: health('healthy', 99.2) })] })
    )
    const bar = wrapper.get('[data-testid="model-health-bar"]')
    expect(bar.attributes('data-health')).toBe('healthy')
    expect(wrapper.get('[data-testid="model-health-rate"]').text()).toBe('99.2%')
    // 后端统计窗口是近 7 天，卡片默认文案写的是「近 24 小时」，必须被覆盖掉
    expect(wrapper.text()).toContain('近 7 天')
    expect(wrapper.text()).not.toContain('近 24 小时')
    // 悬停说明要能说清数据来自哪条渠道、采了多少次
    expect(bar.attributes('title')).toContain('openai-主力')
    expect(bar.attributes('title')).toContain('96')
  })

  it('开关开着但这条模型没有 channel_health：同样不画（后端就是「有就画、没有就不画」）', () => {
    appStoreMock.cachedPublicSettings = { model_plaza_channel_health_enabled: true }
    const wrapper = mountSection(group({ models: [tokenModel()] }))
    expect(wrapper.find('[data-testid="model-health-bar"]').exists()).toBe(false)
  })

  it('老后端/缓存里没有这个开关字段：按关闭处理', () => {
    appStoreMock.cachedPublicSettings = { site_name: 'x' }
    const wrapper = mountSection(
      group({ models: [tokenModel({ channel_health: health('critical', 63.5) })] })
    )
    expect(wrapper.find('[data-testid="model-health-bar"]').exists()).toBe(false)
  })

  it('unknown 档 / 没样本：画灰档，成功率显示「—」而不是 0%', () => {
    appStoreMock.cachedPublicSettings = { model_plaza_channel_health_enabled: true }
    const wrapper = mountSection(
      group({ models: [tokenModel({ channel_health: health('unknown', null, 0) })] })
    )
    expect(wrapper.get('[data-testid="model-health-bar"]').attributes('data-health')).toBe('unknown')
    expect(wrapper.get('[data-testid="model-health-rate"]').text()).toBe('—')
  })

  it('后端把档位写在 healthy 字段上时也认（两个字段都兼容）', () => {
    appStoreMock.cachedPublicSettings = { model_plaza_channel_health_enabled: true }
    const ch: PlazaModelChannelHealth = { ...health('warning', 91.4), state: undefined, healthy: 'warning' }
    const wrapper = mountSection(group({ models: [tokenModel({ channel_health: ch })] }))
    expect(wrapper.get('[data-testid="model-health-bar"]').attributes('data-health')).toBe('warning')
  })
})
