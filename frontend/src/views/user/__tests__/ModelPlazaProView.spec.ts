import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AutoRefreshButton from '@/components/common/AutoRefreshButton.vue'
import { PLAZA_VENDOR_ORDER } from '@/components/modelPlaza/vendorTabs'

/**
 * ⚠️ 这个文件是本页的**契约**：Pro 页现在的形态是「顶部厂商按钮 + 点哪个厂商就铺哪个厂商的模型卡片」。
 *
 * 本轮改动（2026-11-24 主人定）删掉了整个「渠道监控卡」形态（脉冲矩阵、分组成功率、展开定价、
 * 时间档位选择器、平台/分组下拉），所以原来钉那些东西的用例随之删除 —— 那是**功能没了**，
 * 不是把断言改弱。**数据 / 价格 / 健康条 / 计费方式 / 分时价 / 开关与错误态**这几类断言一条没弱，
 * 逐条说明见交接报告。
 */

const { getModelPlaza, getModelPlazaProMatrix, showError, publicSettings } = vi.hoisted(() => ({
  getModelPlaza: vi.fn(),
  getModelPlazaProMatrix: vi.fn(),
  showError: vi.fn(),
  // 可变的公开设置：用例可在 mount 前改它来模拟「Pro 开关关闭」或健康总开关。
  publicSettings: {
    model_plaza_pro_enabled: true,
  } as Record<string, unknown>,
}))

// 视图现在只打广场接口（监控矩阵整块删了）。
vi.mock('@/api/modelPlaza', () => ({ getModelPlaza }))

// 监控矩阵的两个取数函数留着挂 spy：钉死「本页不再请求矩阵」这条契约。
vi.mock('@/api/modelPlazaPro', () => ({
  getModelPlazaProMatrix,
  getModelPlazaProMonitorMatrix: getModelPlazaProMatrix,
}))

// `cachedPublicSettings` 决定 `isFeatureFlagEnabled(FeatureFlags.modelPlazaPro)`：
// 该开关是 opt-in（缺失即为 false），所以必须显式给 true，否则整页会渲染成「未启用」空态。
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ cachedPublicSettings: publicSettings, showError }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  const map: Record<string, string> = {
    'modelPlazaPro.title': '模型广场 Pro',
    'modelPlazaPro.description': '按厂商分档看模型定价',
    'modelPlazaPro.loadFailed': '加载失败',
    'modelPlazaPro.plazaLoadFailed': '模型广场接口加载失败',
    'modelPlazaPro.retry': '重试',
    'modelPlazaPro.disabledTitle': '模型广场 Pro 未启用',
    'modelPlazaPro.disabled': '管理员尚未开启',
    'modelPlazaPro.plazaGateTitle': '依赖的「模型广场」开关未开启',
    'modelPlazaPro.plazaGate': '来自官方模型广场接口，该接口在模型广场开关关闭时不可用',
    'modelPlazaPro.empty': '暂无可展示的模型',
    'modelPlazaPro.emptyFiltered': '当前条件下没有匹配的模型',
    'modelPlazaPro.vendors.aria': '按厂商查看模型',
    'modelPlazaPro.vendors.other': '其他',
  }
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) => {
        if (key === 'modelPlazaPro.pricing.timePricingChip') return `分时价 · ${params?.count} 段`
        if (key === 'modelPlazaPro.pricing.perCallUnit') return '每 次'
        if (key === 'modelPlaza.table.perImage') return '按图片计费'
        if (key === 'modelPlaza.table.perRequest') return '按次计费'
        if (key === 'modelPlaza.table.timePricingRowHintPeak') {
          return `；未含高峰倍率（高峰 ${params?.window} ×${params?.multiplier}）`
        }
        // 自动刷新控件来自官方 `AutoRefreshButton`，它用的是 `common.autoRefresh.*` 四个 key。
        if (key === 'common.autoRefresh.title') return '自动刷新'
        if (key === 'common.autoRefresh.enable') return '开启自动刷新'
        if (key === 'common.autoRefresh.seconds') return `${params?.n} 秒`
        if (key === 'common.autoRefresh.countdown') return `${params?.seconds} 秒后刷新`
        return map[key] ?? key
      },
      locale: { value: 'zh-CN' },
    }),
  }
})

import ModelPlazaProView from '../ModelPlazaProView.vue'
import type { ModelPlazaGroup, ModelPlazaResponse, PlazaModel } from '@/api/modelPlaza'

function plazaModel(name: string): PlazaModel {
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
  }
}

function plazaGroup(id: number, name: string, modelNames: string[], rate = 1.5): ModelPlazaGroup {
  return {
    id,
    name,
    description: '高速稳定',
    platform: 'openai',
    subscription_type: 'standard',
    rate_multiplier: rate,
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
    models: modelNames.map(plazaModel),
  }
}

/**
 * 默认夹具：**7 个厂商各一组 + 一组认不出的模型**。
 * 注意所有分组的 `platform` 都是 `openai` —— 正是「不能按 platform 分厂商」的真实情况。
 */
function plazaResponse(): ModelPlazaResponse {
  return {
    description: '',
    groups: [
      plazaGroup(7, 'codex-官方0.5折', ['gpt-5', 'gpt-5-mini']),
      plazaGroup(8, 'Claude-官方', ['claude-opus-4-1', 'claude-sonnet-4-5']),
      plazaGroup(9, 'DeepSeek-官方', ['deepseek-chat']),
      plazaGroup(10, 'GLM-官方', ['glm-4.6']),
      plazaGroup(11, 'Gemini-官方', ['gemini-2.5-pro']),
      plazaGroup(12, 'Grok-官方', ['grok-4']),
      plazaGroup(13, 'Qwen-官方', ['qwen3-max']),
      plazaGroup(14, '其它-官方', ['o3-mini']),
    ],
  }
}

/** codex 的真实情况：14 个模型在 0.1 / 0.3 / 0.5 折三个分组里各有一份。 */
function codexTriple(): ModelPlazaResponse {
  const names = Array.from({ length: 14 }, (_, i) => `gpt-5.${i}-codex`)
  return {
    description: '',
    groups: [
      plazaGroup(1, 'codex-官方0.3折', names, 0.3),
      plazaGroup(2, 'codex-官方0.1折', names, 0.1),
      plazaGroup(3, 'codex-官方0.5折', names, 0.5),
    ],
  }
}

function mountView() {
  return mount(ModelPlazaProView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        EmptyState: {
          props: ['title', 'description'],
          template: '<div class="empty-state-stub">{{ title }}|{{ description }}</div>',
        },
      },
    },
  })
}

function vendorButtons(wrapper: ReturnType<typeof mountView>): string[] {
  return wrapper.findAll('[data-vendor]').map((button) => button.attributes('data-vendor') ?? '')
}

function cardModels(wrapper: ReturnType<typeof mountView>): string[] {
  return wrapper
    .findAll('[data-testid="model-price-card"]')
    .map((card) => card.attributes('data-model') ?? '')
}

function activeVendor(wrapper: ReturnType<typeof mountView>): string | undefined {
  return wrapper.get('[data-testid="pro-model-grid"]').attributes('data-active-vendor')
}

let wrapper: ReturnType<typeof mountView> | undefined

beforeEach(() => {
  publicSettings.model_plaza_pro_enabled = true
  delete publicSettings.model_plaza_channel_health_enabled
  getModelPlaza.mockReset().mockResolvedValue(plazaResponse())
  getModelPlazaProMatrix.mockReset()
  showError.mockReset()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
})

describe('ModelPlazaProView —— 顶部厂商按钮 + 点哪个出哪个厂商的模型卡片', () => {
  it('按钮只列有数据的厂商，顺序固定，默认选中第一个有数据的', async () => {
    wrapper = mountView()
    await flushPromises()

    // 主人给的顺序：codex → Claude → DeepSeek → GLM → Gemini → Grok → Qwen，认不出的排最后。
    expect(vendorButtons(wrapper)).toEqual([
      'codex',
      'Claude',
      'DeepSeek',
      'GLM',
      'Gemini',
      'Grok',
      'Qwen',
      'other',
    ])
    // 「其他」这一档左边没有官方 logo，退化成一枚小圆点，所以按钮的 text() 前面会多一个「·」；
    // 这里只断言文字部分在，不把图标算进等值比较。
    expect(wrapper.get('[data-vendor="other"]').text()).toContain('其他')

    // 默认选中第一个有数据的（codex），并且用的是站内既有的 .tab-active 选中态。
    expect(activeVendor(wrapper)).toBe('codex')
    expect(wrapper.get('[data-vendor="codex"]').classes()).toContain('tab-active')
    expect(wrapper.get('[data-vendor="codex"]').attributes('aria-selected')).toBe('true')
    expect(wrapper.get('[data-vendor="Claude"]').attributes('aria-selected')).toBe('false')
  })

  it('没有模型的厂商不出现（不造「点了什么都没有」的空按钮）', async () => {
    getModelPlaza.mockResolvedValue({
      description: '',
      groups: [plazaGroup(7, 'codex-官方0.5折', ['gpt-5'])],
    })
    wrapper = mountView()
    await flushPromises()

    expect(vendorButtons(wrapper)).toEqual(['codex'])
    expect(wrapper.find('[data-vendor="Claude"]').exists()).toBe(false)
    expect(wrapper.find('[data-vendor="other"]').exists()).toBe(false)
  })

  it('点某个厂商按钮 → 只出现该厂商的卡片、数量正确、选中态跟着换', async () => {
    wrapper = mountView()
    await flushPromises()

    expect(cardModels(wrapper).sort()).toEqual(['gpt-5', 'gpt-5-mini'])

    await wrapper.get('[data-vendor="Claude"]').trigger('click')
    expect(activeVendor(wrapper)).toBe('Claude')
    expect(cardModels(wrapper).sort()).toEqual(['claude-opus-4-1', 'claude-sonnet-4-5'])
    expect(wrapper.get('[data-vendor="Claude"]').classes()).toContain('tab-active')
    expect(wrapper.get('[data-vendor="codex"]').classes()).not.toContain('tab-active')

    await wrapper.get('[data-vendor="Gemini"]').trigger('click')
    expect(activeVendor(wrapper)).toBe('Gemini')
    expect(cardModels(wrapper)).toEqual(['gemini-2.5-pro'])

    await wrapper.get('[data-vendor="Qwen"]').trigger('click')
    expect(cardModels(wrapper)).toEqual(['qwen3-max'])
  })

  it('认不出前缀的模型落「其他」，不硬塞进某个厂商', async () => {
    wrapper = mountView()
    await flushPromises()

    // 打开「其他」之前，各厂商页里都不该出现 o3-mini。
    expect(cardModels(wrapper)).not.toContain('o3-mini')

    await wrapper.get('[data-vendor="other"]').trigger('click')
    expect(cardModels(wrapper)).toEqual(['o3-mini'])
  })

  it('codex 的同一模型在 3 个不同倍率的分组里 → 出 42 张卡（2026-12-12 主人：不同倍率各一张）', async () => {
    getModelPlaza.mockResolvedValue(codexTriple())
    wrapper = mountView()
    await flushPromises()

    const cards = wrapper.findAll('[data-testid="model-price-card"]')
    // 旧规则是 14 张（一个模型只留最便宜那份）；主人 2026-12-12 要求「不同倍率各一张卡」
    expect(cards).toHaveLength(42)
    expect(new Set(cardModels(wrapper)).size).toBe(14)

    // 每个模型三张卡，按倍率从便宜到贵连在一起：0.1 折在前、0.5 折在后。
    // 实付 = 5e-6 × 倍率 × 1_000_000 → 0.1 折 $0.5、0.3 折 $1.5、0.5 折 $2.5；官方仍是 $5。
    expect(cards[0].text()).toContain('codex-官方0.1折')
    expect(cards[0].get('[data-testid="price-ours-input"]').text()).toBe('$0.5')
    expect(cards[0].get('[data-testid="price-official-input"]').text()).toBe('$5')
    expect(cards[2].text()).toContain('codex-官方0.5折')
    expect(cards[2].get('[data-testid="price-ours-input"]').text()).toBe('$2.5')
  })

  /*
    价格口径护栏（这条最容易出错，必须钉死）：
    接口给的是 **per token**（输入 5e-6 / 输出 3e-5），分组倍率 1.5。
    卡片必须和官方价格表一个口径：实付 = 单价 × 倍率 × 1_000_000 → 输入 $7.5 / 输出 $45；
    官方 = 单价 × 1_000_000 → 输入 $5 / 输出 $30。
    谁哪天在 Pro 页「顺手再写一套换算」，这里会先红。
  */
  it('卡片价格与官方价格表同口径：per token → per 1M，实付再乘本条倍率', async () => {
    wrapper = mountView()
    await flushPromises()

    const card = wrapper.get('[data-testid="model-price-card"][data-model="gpt-5"]')
    expect(card.get('[data-testid="price-ours-input"]').text()).toBe('$7.5')
    expect(card.get('[data-testid="price-ours-output"]').text()).toBe('$45')
    expect(card.get('[data-testid="price-official-input"]').text()).toBe('$5')
    expect(card.get('[data-testid="price-official-output"]').text()).toBe('$30')
    // 倍率由卡片按「本站输入 ÷ 官方输入」自己算：7.5 ÷ 5 = 1.5x
    expect(card.get('[data-testid="model-ratio"]').text()).toBe('1.5x')
  })

  /*
    健康条护栏：卡片必须带「渠道健康条」，数据直接来自广场接口的 channel_health（线上开关已打开）。
    ⚠️ 总开关 model_plaza_channel_health_enabled 关着时后端连字段都不返回，卡片整行不画
    （不画灰条、也不写「未采集」）—— 这条负向断言同样要守住。
  */
  it('卡片带渠道健康条（数据取自广场接口的 channel_health），总开关关着就整行不画', async () => {
    publicSettings.model_plaza_channel_health_enabled = true
    const group = plazaGroup(7, 'codex-官方0.5折', ['gpt-5'])
    group.models[0].channel_health = {
      state: 'healthy',
      success_rate: 99.2,
      sample_count: 96,
      checked_at: '2026-11-24T02:00:00Z',
      channel_name: 'openai-主力',
      upstream: 'api.openai.com',
    }
    getModelPlaza.mockResolvedValue({ description: '', groups: [group] })

    wrapper = mountView()
    await flushPromises()

    const bar = wrapper.get('[data-testid="model-health-bar"]')
    expect(bar.attributes('data-health')).toBe('healthy')
    expect(wrapper.get('[data-testid="model-health-rate"]').text()).toBe('99.2%')
    // 广场健康窗口是近 7 天，卡片默认文案「近 24 小时」必须被覆盖
    expect(wrapper.text()).toContain('近 7 天')

    // 负向：总开关关着 → 后端不返回 channel_health → 这一整行不画。
    publicSettings.model_plaza_channel_health_enabled = false
    wrapper.unmount()
    wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('[data-testid="model-health-bar"]').exists()).toBe(false)
  })

  /*
    价格表里「按次 / 按图计费」和「分时倍率」原来各占一行，换成卡片后必须补回来，
    否则用户会以为「价格丢了」或「分时价没了」。这两条钉的就是卡片真的把它们说出来了。

    ⚠️ 2026-11-24 起生图模型（gpt-image-* / 按图片计费）在 Pro 页先不出卡，
    所以这条用例的夹具从「按图片计费」改成「按次计费」：钉的还是同一件事 ——
    非 token 计费的模型必须挂一枚说明计费方式的胶囊、且不挂「按上下文长度分档」胶囊，
    只是换成另一种在 Pro 页还能出现的计费方式。生图出不出卡另有下面那条用例钉。
  */
  it('按次计费的模型在卡片上标出计费方式（五个价目格全是「—」也不像丢价）', async () => {
    const group = plazaGroup(7, 'codex-官方0.5折', ['gpt-5'])
    group.models[0].pricing = {
      ...group.models[0].pricing!,
      billing_mode: 'per_request',
      per_request_price: 0.03,
    }
    getModelPlaza.mockResolvedValue({ description: '', groups: [group] })

    wrapper = mountView()
    await flushPromises()

    const card = wrapper.get('[data-testid="model-price-card"]')
    // 文案与官方价格表逐字相同（那边 i18n key 也是 modelPlaza.table.perRequest），不另造词
    expect(card.get('[data-testid="billing-mode-chip"]').text()).toBe('按次计费')
    // 非 token 计费不挂「按上下文长度分档」胶囊（那是分辨率档，说成上下文档会说错话）
    expect(card.find('[data-testid="tier-count-chip"]').exists()).toBe(false)
  })

  /*
    生图先不出卡（主人 2026-11-24：「生图的先不展示」）。
    线上 codex 组是 19 个模型：14 个文字 + 5 个 gpt-image-*；Pro 页只该铺 14 张卡。
  */
  it('生图模型（gpt-image-*）在 Pro 页不出卡：codex 从 19 张变 14 张', async () => {
    const text = Array.from({ length: 14 }, (_, i) => `gpt-5.${i}-codex`)
    const images = [
      'gpt-image-2',
      'gpt-image-2.5-flare',
      'gpt-image-2.5-sunburst',
      'gpt-image-2.6-flare',
      'gpt-image-2.6-sunburst',
    ]
    getModelPlaza.mockResolvedValue({
      description: '',
      groups: [plazaGroup(7, 'codex-官方0.5折', [...text, ...images])],
    })

    wrapper = mountView()
    await flushPromises()

    const models = cardModels(wrapper)
    expect(models).toHaveLength(14)
    expect(models.some((name) => name.startsWith('gpt-image-'))).toBe(false)
    expect([...models].sort()).toEqual([...text].sort())
  })

  it('配置了分时倍率的模型在卡片上挂「分时价」胶囊，悬停给出时段与倍率', async () => {
    const group = plazaGroup(7, 'codex-官方0.5折', ['gpt-5'])
    group.models[0].time_pricing = {
      timezone: 'Asia/Shanghai',
      periods: [{ start_time: '00:30:00', end_time: '08:30:00', multiplier: 0.5 }],
    }
    getModelPlaza.mockResolvedValue({ description: '', groups: [group] })

    wrapper = mountView()
    await flushPromises()

    const chip = wrapper.get('[data-testid="time-pricing-chip"]')
    expect(chip.text()).toBe('分时价 · 1 段')
    // 明细口径与价格表 formatTimeWindow 一致：整分钟省略秒、倍率带 ×
    expect(chip.attributes('title')).toContain('00:30–08:30 ×0.5')
  })

  it('只请求广场接口，不再请求监控矩阵（少一次网络请求）', async () => {
    wrapper = mountView()
    await flushPromises()

    expect(getModelPlaza).toHaveBeenCalledTimes(1)
    expect(getModelPlazaProMatrix).not.toHaveBeenCalled()
  })

  it('每次重新进入页面都回到第一个有数据的厂商，绝不记住上次选的', async () => {
    wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-vendor="Grok"]').trigger('click')
    expect(activeVendor(wrapper)).toBe('Grok')

    // 切到别的页面再切回来 = 组件销毁重建（本项目没有 keep-alive，已全仓确认）
    wrapper.unmount()
    wrapper = undefined
    getModelPlaza.mockClear()

    wrapper = mountView()
    await flushPromises()

    // 必须回到第一个厂商，而不是用户上次点的 Grok。
    // 这条断言同时是护栏：任何人给本视图加 keep-alive、或把选中厂商持久化到
    // localStorage / sessionStorage / pinia / URL query，这里都会立刻变红。
    expect(getModelPlaza).toHaveBeenCalledTimes(1)
    expect(activeVendor(wrapper)).toBe('codex')
  })

  it('工具栏不悬浮：滚动时随页面一起往上走，不挡着卡片', async () => {
    wrapper = mountView()
    await flushPromises()

    const section = wrapper.get('[data-testid="pro-toolbar"]')
    const cls = section.classes()
    // 主人明确要求这块不要一直悬浮挡着。锁死防止有人「好心」把 sticky 加回来 ——
    // 历史上它曾是 `sticky top-0 z-20`，被官方 z-30 顶栏（h-16 = 64px）压掉标题行。
    expect(cls).not.toContain('sticky')
    expect(cls).not.toContain('top-0')
    expect(cls).not.toContain('top-16')
    expect(section.attributes('style') ?? '').not.toContain('sticky')
  })

  it('空态：一个模型都拿不到时只有空态文案，没有按钮也没有网格', async () => {
    getModelPlaza.mockResolvedValue({ description: '', groups: [] })
    wrapper = mountView()
    await flushPromises()

    expect(wrapper.text()).toContain('暂无可展示的模型')
    expect(vendorButtons(wrapper)).toEqual([])
    expect(wrapper.find('[data-testid="pro-model-grid"]').exists()).toBe(false)
  })

  it('官方模型广场门禁关闭（404）时点名「模型广场」开关', async () => {
    getModelPlaza.mockRejectedValue({ status: 404, message: 'model plaza disabled' })
    wrapper = mountView()
    await flushPromises()

    // 这是回归断言：曾经把官方门禁的 404 当成 Pro 自身的门禁，
    // 导致「Pro 开关明明开着、页面却说没启用」，把管理员指向一个本来就开着的开关。
    expect(wrapper.text()).toContain('依赖的「模型广场」开关未开启')
    expect(wrapper.text()).not.toContain('模型广场 Pro 未启用')
    expect(showError).not.toHaveBeenCalled()
    expect(wrapper.findAll('[data-testid="model-price-card"]')).toHaveLength(0)
  })

  it('Pro 自身开关关闭时展示「未启用」空态', async () => {
    publicSettings.model_plaza_pro_enabled = false
    wrapper = mountView()
    await flushPromises()

    expect(wrapper.text()).toContain('模型广场 Pro 未启用')
    expect(showError).not.toHaveBeenCalled()
  })

  it('广场接口失败时整页错误态并给出重试按钮，重试会再打一次接口', async () => {
    getModelPlaza.mockRejectedValue({ status: 500, message: 'boom' })
    wrapper = mountView()
    await flushPromises()

    expect(wrapper.text()).toContain('boom')
    expect(showError).toHaveBeenCalledWith('boom')
    expect(wrapper.text()).toContain('重试')
    expect(wrapper.findAll('[data-testid="model-price-card"]')).toHaveLength(0)

    await wrapper.get('.btn-secondary').trigger('click')
    await flushPromises()
    expect(getModelPlaza).toHaveBeenCalledTimes(2)
  })

  /*
    自动刷新接线测试（原来那套时间档位已随渠道卡一起删掉，这里只验接线）。

    ⚠️ 只验「接线」，不验定时器本身：定时 / 倒计时 / localStorage 全部来自官方
    `composables/useAutoRefresh.ts` + `components/common/AutoRefreshButton.vue`（原样复用、
    官方文件零改动），其行为已由官方 `ChannelStatusV1View.refresh.spec.ts` 全程覆盖。
    本页要保证的只有一件事：**这两个官方组件真的挂上去了、而且一进来就是运行态**。
  */
  it('接上官方自动刷新：一进页面就是开启态，档位 30/60/120 秒并显示倒计时', async () => {
    wrapper = mountView()
    await flushPromises()

    // 官方 `AutoRefreshButton` 的倒计时文案：`common.autoRefresh.countdown` + seconds 参数。
    // 用正则而不是写死「60」——倒计时每秒都在走，写死数字会变成时间敏感的脆断言。
    expect(wrapper.text()).toMatch(/\d+ 秒后刷新/)

    // 档位按钮要展开下拉才渲染，所以直接断言**传给官方组件的 props**：更精准，也不受渲染时机影响。
    const btn = wrapper.findComponent(AutoRefreshButton)
    expect(btn.exists()).toBe(true)
    expect(btn.props('enabled')).toBe(true)
    expect(btn.props('intervals')).toEqual([30, 60, 120])
    expect(btn.props('intervalSeconds')).toBe(60)

    // ⚠️ 回归护栏：这个下拉菜单被裁过一次 —— 它在 `.overflow-x-auto` 里面时，
    // 因为 CSS 会把另一轴的 visible 强制算成 auto，整个浮层被容器高度裁掉，
    // 只剩第一行「启用自动刷新」，30/60/120 三档全看不见。
    // 所以自动刷新控件必须待在滚动容器**外面**。
    const scroller = wrapper.find('.overflow-x-auto')
    expect(scroller.exists()).toBe(true)
    expect(scroller.findComponent(AutoRefreshButton).exists()).toBe(false)
  })

  it('手动刷新按钮已删除：工具栏不再有独立刷新按钮，要立刻刷新只能靠自动刷新控件', async () => {
    wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-testid="pro-refresh"]').exists()).toBe(false)
    expect(wrapper.findComponent(AutoRefreshButton).exists()).toBe(true)
    // 删除后不再有多余的「刷新」文案按钮（`modelPlazaPro.refresh` 已无消费点）。
    expect(wrapper.text()).not.toContain('modelPlazaPro.refresh')
  })
})

  /*
    底部「也支持该模型的分组」接线护栏。

    卡片本来就有这一块，但 Pro 页一直没传 altGroups，所以线上根本看不到 —— 主人 2026-11-24 点名要它。
    Pro 页需要登录态，本地看不到实物，所以这里用**挂载单测**证明它真的接上了、而且口径是对的：
      1. 非专属的分组**全都**列上 —— 包含卡片头部那个（主人 2026-11-24 16:2x 改的规则）；
      2. 按倍率升序（便宜的在前）。
  */
  it('底部补上「也支持该模型的分组」：非专属全列（含头部那个）、按倍率升序', async () => {
    getModelPlaza.mockResolvedValue(codexTriple())
    wrapper = mountView()
    await flushPromises()

    const cards = wrapper.findAll('[data-testid="model-price-card"]')
    const card = cards[0]
    // 头部是 0.1 折（最便宜的那份）；按新规则它也会作为第一枚胶囊再出现一次
    expect(card.text()).toContain('codex-官方0.1折')
    const chipTexts = card
      .findAll('[data-testid="alt-group-chip"]')
      .map((chip) => chip.text())
    expect(chipTexts).toEqual([
      'codex-官方0.1折 · 0.1x',
      'codex-官方0.3折 · 0.3x',
      'codex-官方0.5折 · 0.5x',
    ])
    // 14 张卡每张都要有这一块：这是按模型算出来的字段，不是只喂了第一张
    for (const item of cards) {
      expect(item.findAll('[data-testid="alt-group-chip"]')).toHaveLength(3)
    }
  })

  /*
    新契约护栏（2026-11-24 主人追加）：后端在每个模型上带回 supporting_groups ——
    它含**只有账号、没挂渠道**的月卡各档与「全部分组」，这些分组前端自己推不出来。
    这条断言证明：Pro 页真的把后端那份用上了（顺序照后端给的），而不是还在用本地推导。
  */
  it('后端给了 supporting_groups 时：卡片照它渲染（月卡有标记），顺序不重排', async () => {
    const response = plazaResponse()
    // 只给 codex 那一组的模型挂上新字段，模拟「后端已上线」
    const codex = response.groups[0]
    codex.models = codex.models.map((item) => ({
      ...item,
      supporting_groups: [
        // 故意把月卡放在第一个（倍率 1，不是最低）：前端要是自己排过，它就会被挪到后面
        { name: '月卡-引流-$10', rate_multiplier: 1, subscription: true },
        // 这个分组没挂在当前响应的 groups[].models 里（线上就是「只绑账号、没挂渠道」那种），
        // 所以它的倍率只能信后端给的 0.5 —— 前端没有本地依据去覆盖它。
        { name: 'codex-官方0.5折B', rate_multiplier: 0.5, subscription: false },
        { name: '全部分组', rate_multiplier: 1, subscription: false },
      ],
    }))
    getModelPlaza.mockResolvedValue(response)
    wrapper = mountView()
    await flushPromises()

    const card = wrapper.get('[data-testid="model-price-card"]')
    const chips = card.findAll('[data-testid="alt-group-chip"]')
    expect(chips).toHaveLength(3)
    expect(chips[0].text()).toContain('月卡-引流-$10 · 1x')
    expect(chips[1].text()).toContain('codex-官方0.5折B · 0.5x')
    expect(chips[2].text()).toContain('全部分组 · 1x')
    // 订阅型有视觉区分（小签），另外两枚没有
    expect(chips.map((chip) => chip.find('[data-testid="alt-group-chip-subscription"]').exists())).toEqual([
      true,
      false,
      false,
    ])
  })

  it('只有一个（非专属）分组支持该模型时，那 1 枚胶囊照样显示', async () => {
    wrapper = mountView()
    await flushPromises()

    const card = wrapper.get('[data-testid="model-price-card"]')
    // ⚠️ 这条断言在 2026-11-24 16:2x 被主人改过：旧规则下这里是 0 枚、整块连标题都不出现。
    // 现在「只要不是专属的都填进去」，所以只支持它的那一个（= 头部那个）也要列出来 ——
    // 线上其余 6 家每家每题就是这 1 枚。
    const chips = card.findAll('[data-testid="alt-group-chip"]')
    expect(chips).toHaveLength(1)
    expect(chips[0].text()).toContain('codex-官方0.5折')
    expect(card.text()).toContain('也支持该模型的分组')
  })

/*
  厂商按钮这一排的两件事（主人 2026-11-24 15:2x）：
    ① 7 个按钮要**等宽铺满整栏**，不能挤在左边留一大片空白；
    ② 每家配自己的**品牌专属色**（hex 由 inline style 以 CSS 变量下发，不能写成 Tailwind 类名）。
  下面三条分别钉「等宽」「配色」「其他不掺进那 7 格」。
*/
describe('ModelPlazaProView —— 厂商按钮：7 个等宽铺满 + 品牌专属色', () => {
  /*
    期望表照抄主人给的色值表（亮色 + 深色两份）。
    故意在测试里再写一遍：源表头文件改了这里要红，而不是测试跟着源表一起漂。
  */
  const EXPECTED_BRANDS: Record<string, { brand: string; brandDark: string }> = {
    codex: { brand: '#10A37F', brandDark: '#2DD4A8' },
    Claude: { brand: '#D97757', brandDark: '#E89A7C' },
    DeepSeek: { brand: '#4D6BFE', brandDark: '#8FA2FF' },
    GLM: { brand: '#3A5BFF', brandDark: '#8B9BFF' },
    Gemini: { brand: '#4285F4', brandDark: '#8AB4F8' },
    Grok: { brand: '#111827', brandDark: '#E5E7EB' },
    Qwen: { brand: '#615CED', brandDark: '#A5A1F4' },
  }

  /** jsdom 序列化 inline style 时会在冒号后补空格，比之前先去掉空白，别让格式差异绊倒断言。 */
  function styleOf(button: { attributes: (name: string) => string | undefined }): string {
    return (button.attributes('style') ?? '').replace(/\s+/g, '')
  }

  it('7 个厂商按钮在同一个 7 列网格里等宽铺满整行', async () => {
    wrapper = mountView()
    await flushPromises()

    const grid = wrapper.get('[data-testid="pro-vendor-grid"]')
    expect(grid.classes()).toContain('grid')
    // 网格的列宽天然相等 —— 「等宽」靠这条，而不是给每个按钮算 flex-basis
    // 2026-12-10：列数不再写死 7 —— 多了「生图」这一档，改成按实际按钮数等分（data-cols）。
    expect(grid.classes()).toContain('grid')
    expect(grid.attributes('data-cols')).toBe('7')

    const buttons = grid.findAll('[data-vendor]')
    expect(buttons).toHaveLength(7)
    expect(buttons.map((button) => button.attributes('data-vendor'))).toEqual([...PLAZA_VENDOR_ORDER])
    for (const button of buttons) {
      // w-full 撑满自己那一列；min-w-0 是长名字（DeepSeek）能截断、把整行撑破的护栏
      expect(button.classes()).toContain('w-full')
      expect(button.classes()).toContain('min-w-0')
      // 选中态仍然复用站内既有的 .tab / .tab-active，不自创第二套
      expect(button.classes()).toContain('tab')
    }

    // 窄屏不换行、也不把字压扁：整排保持最小宽度，由外层 overflow-x-auto 左右划
    expect(wrapper.get('[role="tablist"]').classes()).toContain('min-w-[42rem]')
    // 铺满整行：光有 min-w-[42rem] 不够 —— 作为 flex 子项还得有 width:100%，
    // 否则浏览器按「内容多宽就多宽」定宽，整排会缩在左边（主人 2026-11-24 16:2x 的截图）。
    expect(wrapper.get('[role="tablist"]').classes()).toContain('w-full')
  })

  it('每个厂商按钮都拿到自己的品牌色（inline style 的 CSS 变量，逐条比期望表）', async () => {
    wrapper = mountView()
    await flushPromises()

    for (const [vendor, expected] of Object.entries(EXPECTED_BRANDS)) {
      const style = styleOf(wrapper.get(`[data-vendor="${vendor}"]`))
      expect(style).toContain(`--vb:${expected.brand}`)
      // 深色主题必须另有一套 hex：xAI 黑 #111827 落在深色底上等于看不见
      expect(style).toContain(`--vb-dark:${expected.brandDark}`)
      // 选中态淡底 = 同一个品牌色 + 透明度后缀，不是另造一种颜色
      expect(style).toContain(`--vb-tint:${expected.brand}14`)
      expect(style).toContain(`--vb-tint-dark:${expected.brandDark}2e`)
    }
  })

  it('配色是点缀级：只有选中的那个按钮被染上品牌色，其余是白底灰字 + 品牌色小圆点', async () => {
    wrapper = mountView()
    await flushPromises()

    const active = wrapper.get('[data-vendor="codex"]')
    expect(active.classes()).toContain('tab-active')
    expect(active.classes()).toContain('vendor-tab-active')

    const idle = wrapper.get('[data-vendor="Claude"]')
    expect(idle.classes()).not.toContain('vendor-tab-active')
    // 未选中也要有品牌识别：左边那个小圆点用这家自己的色（颜色由 scoped 样式从 CSS 变量取）
    // 小圆点在 2026-12-10 换成了各家的 logo（VendorLogo 组件，data-vendor-logo 定位）
    expect(idle.find('[data-vendor-logo]').exists()).toBe(true)
    expect(idle.classes()).toContain('bg-white')

    // 点另一个厂商 → 选中的染色跟着换
    await idle.trigger('click')
    expect(wrapper.get('[data-vendor="Claude"]').classes()).toContain('vendor-tab-active')
    expect(wrapper.get('[data-vendor="codex"]').classes()).not.toContain('vendor-tab-active')
  })

  it('「其他」另起一行，不占那 7 格（不把等宽挤坏），顺序仍在最后', async () => {
    wrapper = mountView()
    await flushPromises()

    expect(vendorButtons(wrapper)).toEqual([...PLAZA_VENDOR_ORDER, 'other'])
    expect(wrapper.find('[data-testid="pro-vendor-grid"] [data-vendor="other"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="pro-vendor-grid-other"] [data-vendor="other"]').exists()).toBe(
      true,
    )
  })
})

/**
 * 「生图」页签（2026-12-10 主人：「上方加一个生图，为生图模型单开一个与现有的 codex、Claude
 * 等一样的界面；对应的卡片内不需要官方售价，不需要渠道健康的显示、所有与上游有关的都不显示」）。
 *
 * 这几条断言就是那句话的合同：tab 在最前面、默认不抢 codex、卡片上没有官方售价框和健康条。
 */
function imageModel(name: string): PlazaModel {
  return {
    name,
    platform: 'openai',
    pricing: {
      billing_mode: 'image',
      input_price: null,
      output_price: null,
      cache_write_price: null,
      cache_read_price: null,
      image_input_price: 0.03,
      image_output_price: null,
      per_request_price: null,
      intervals: [],
    },
    official_pricing: null,
  }
}

function responseWithImage(): ModelPlazaResponse {
  const imageGroup = plazaGroup(20, '生图-官方', [])
  imageGroup.models = [imageModel('gpt-image-2.6-flare'), imageModel('gpt-image-2.5-sunburst')]
  return {
    description: '',
    groups: [...plazaResponse().groups, imageGroup],
  }
}

describe('ModelPlazaProView —— 生图单独一个页签', () => {
  it('有生图模型时最前面多一个「生图」按钮，默认仍落在 codex（不抢默认位置）', async () => {
    getModelPlaza.mockResolvedValue(responseWithImage())
    wrapper = mountView()
    await flushPromises()

    const buttons = vendorButtons(wrapper)
    expect(buttons[0]).toBe('image')
    // 7 个厂商还在，顺序没变，认不出的仍排最后
    expect(buttons.slice(1)).toEqual([...PLAZA_VENDOR_ORDER, 'other'])
    // 一进页面看到的还是 codex 的文字模型卡，不是生图卡
    expect(activeVendor(wrapper)).toBe('codex')
    expect(cardModels(wrapper).every((name) => !name.startsWith('gpt-image-'))).toBe(true)
  })

  it('点「生图」→ 只铺生图卡，而且没有官方售价框、没有渠道健康条', async () => {
    getModelPlaza.mockResolvedValue(responseWithImage())
    wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-vendor="image"]').trigger('click')
    await flushPromises()

    expect(activeVendor(wrapper)).toBe('image')
    // 生图模型按发布时间（版本号）降序：2.6 在 2.5 前面
    expect(cardModels(wrapper)).toEqual(['gpt-image-2.6-flare', 'gpt-image-2.5-sunburst'])

    for (const card of wrapper.findAll('[data-testid="model-price-card"]')) {
      expect(card.find('[data-testid="price-official"]').exists()).toBe(false)
      expect(card.find('[data-testid="model-health-bar"]').exists()).toBe(false)
      expect(card.text()).not.toContain('官方售价')
      // 「所有与上游有关的都不显示」：连「暂无采样」这种上游采集状态的文案也不出现
      expect(card.text()).not.toContain('暂无采样')
      // 本站售价照旧在（生图是按张计费，价目格是「—」，但框必须在）
      expect(card.find('[data-testid="price-ours"]').exists()).toBe(true)
    }
  })

  it('没有生图模型时不出现「生图」按钮（不留空档）', async () => {
    wrapper = mountView()
    await flushPromises()
    expect(vendorButtons(wrapper)).not.toContain('image')
  })

  /*
    2026-12-12 主人对生图卡的三条要求（原话：「'按图片计费'改为按次计费；缓存输入改为 0；
    输入则是实际的按次收费的辰数实际收费」）。

    取值口径与线上实收一致（已用 usage_logs 核对：gpt-image-2.6-flare 一次 = $0.004470939
    = 渠道按次价 0.1490313 × 分组倍率 0.03），所以这里就用这两个真实数字钉死：
      · 输入 = 0.1490313 × 0.03 = $0.0045（不是 token 单价 $0.15）；
      · 缓存输入 = $0；
      · 胶囊文案 = 按次计费；单位 = 每 次；倍率仍是 0.03x（不从两个不同量纲的数相除）。
  */
  it('生图卡：按次计费 + 输入摆每次实付 + 缓存输入 0 + 单位「每 次」', async () => {
    const imageGroup = plazaGroup(20, '生图-0.03/张', [], 0.03)
    const priced = imageModel('gpt-image-2.6-flare')
    priced.pricing = {
      ...priced.pricing!,
      input_price: 5e-6,
      output_price: 0,
      cache_read_price: 1.25e-6,
      per_request_price: 0.1490313,
    }
    priced.rate_multiplier = 0.03
    imageGroup.models = [priced]
    getModelPlaza.mockResolvedValue({ description: '', groups: [imageGroup] })

    wrapper = mountView()
    await flushPromises()

    const card = wrapper.get('[data-testid="model-price-card"][data-model="gpt-image-2.6-flare"]')
    expect(card.get('[data-testid="billing-mode-chip"]').text()).toBe('按次计费')
    // token 单价 5e-6 × 0.03 × 1M = $0.15 是**错的**展示（这次要修的就是它）
    expect(card.get('[data-testid="price-ours-input"]').text()).toBe('$0.0045')
    expect(card.get('[data-testid="price-ours-cache-read"]').text()).toBe('$0')
    expect(card.get('[data-testid="price-unit"]').text()).toBe('每 次')
    expect(card.get('[data-testid="model-ratio"]').text()).toBe('0.03x')
  })

  it('生图卡没有按次价时「输入」显示「—」，绝不拿 token 单价顶上', async () => {
    getModelPlaza.mockResolvedValue(responseWithImage())
    wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-vendor="image"]').trigger('click')
    await flushPromises()

    const card = wrapper.get('[data-testid="model-price-card"]')
    // 夹具里 per_request_price / intervals 都是空的：不知道一次多少钱，就不能编一个
    expect(card.get('[data-testid="price-ours-input"]').text()).toBe('—')
    expect(card.get('[data-testid="price-ours-cache-read"]').text()).toBe('$0')
  })
})