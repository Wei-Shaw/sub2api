import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import ModelPriceCard from '../ModelPriceCard.vue'

/**
 * 价格卡单测。
 *
 * 重点是「两个框要在同一张卡里、并且分得清清楚楚」：
 * 本站售价（绿标题 + 深色大数字）和官方售价（灰标题 + 灰色小数字）。
 * 如果哪天有人把右边那个框改得跟左边一样重，价格对比就没意义了，所以这里连字号大小一起测。
 */

const props = {
  model: 'gpt-6.2-astra',
  platform: 'OPENAI',
  groupName: 'gpt系列',
  ratio: 0.12,
  ours: { input: 0.96, cacheWrite: 1.2, cacheWrite12h: 2.4, cacheRead: 0.048, output: 4.8 },
  official: { input: 1.25, cacheWrite: 1.5, cacheWrite12h: 3, cacheRead: 0.06, output: 6 },
  health: 'healthy' as const,
  successRate: 99.2,
  // 逐次探测序列（后端的 channel_health.probes）：健康行那排竖条唯一的数据源。
  probes: ['h', 'h', 'w', 'c'],
  altGroups: [{ name: '科研专用', ratio: 0.5 }],
  ultraFastRatio: 3
}

describe('ModelPriceCard', () => {
  it('头部：徽章、模型名、倍率都在；渠道/分组名不再显示（2026-11-26 主人要求）', () => {
    const wrapper = mount(ModelPriceCard, { props })
    // 徽章文案由外面传进来（Pro 页传的是厂商名），组件只负责加 @
    expect(wrapper.get('[data-testid="model-platform-badge"]').text()).toBe('@OPENAI')
    expect(wrapper.text()).toContain('gpt-6.2-astra')
    // 主人原话「去掉 codex-官方0.1折这些渠道的提示」：分组名不许再出现在可见文字里，
    // 只留在倍率胶囊的悬停说明上（信息不丢，但不再占版面）
    expect(wrapper.text()).not.toContain('gpt系列')
    expect(
      wrapper.get('[data-testid="model-ratio"]').element.parentElement?.getAttribute('title')
    ).toBe('gpt系列')
    // 倍率不再是外面传的 0.12，而是卡片自己用 0.96 ÷ 1.25 算出来的 0.768
    expect(wrapper.text()).toContain('0.768x')
    expect(wrapper.text()).toContain('每 1M tokens')
  })

  it('倍率要看得见：13px 加粗 + 独立的「倍率」小标签（2026-11-26 主人要求「明显一点」）', () => {
    const wrapper = mount(ModelPriceCard, { props })
    const chip = wrapper.get('[data-testid="model-ratio"]')
    // 2026-12-10：卡面字号统一收在 13px（主人要求「比左侧导航栏的 14px 小一档」）
    expect(chip.classes()).toContain('text-[13px]')
    expect(chip.classes()).toContain('font-bold')
    // 外面那枚胶囊里还要有「倍率」两个字，否则消费者看到 0.768x 不知道说的是什么
    expect(chip.element.parentElement?.textContent).toContain('倍率')
  })

  it('倍率自己算：0.96 ÷ 1.25 = 0.768x，而不是外面传进来的 0.12', () => {
    // 2026-11-23 主人定死：倍率 = 本站输入 ÷ 官方输入。
    // 预览页 mock 里把这个值写死成 0.12，可卡片框里摆的是 0.96 / 1.25 ——
    // 同一张卡上「倍率」和「价格」对不上账，客户会以为我们算错钱。
    // 所以：算得出来就以算出来的为准，跟传进来的不一致也以算出来的为准。
    const wrapper = mount(ModelPriceCard, { props })
    const ratio = wrapper.get('[data-testid="model-ratio"]')
    expect(ratio.text()).toBe('0.768x')
    // 这行小字要能自解释：鼠标停上去得看得出倍率是怎么来的
    expect(ratio.attributes('title')).toBe('倍率 = 本站输入 ÷ 官方输入')
  })

  it('官方输入是 null：算不出来，退回传进来的 ratio', () => {
    const wrapper = mount(ModelPriceCard, {
      props: { ...props, ratio: 0.12, official: { ...props.official, input: null } }
    })
    expect(wrapper.get('[data-testid="model-ratio"]').text()).toBe('0.12x')
  })

  it('官方输入是 0：不能除出 Infinity，退回传进来的 ratio', () => {
    const wrapper = mount(ModelPriceCard, {
      props: { ...props, ratio: 0.12, official: { ...props.official, input: 0 } }
    })
    const text = wrapper.get('[data-testid="model-ratio"]').text()
    expect(text).toBe('0.12x')
    expect(text).not.toContain('Infinity')
    expect(text).not.toContain('NaN')
  })

  it('本站输入是 0：也不写 0x，退回传进来的 ratio', () => {
    // 0 元输入价要么是数据没填、要么是我们白送；不管哪种，
    // 倍率写「0x」都会被人读成「连官方价的一成都不到」，不如用兜底值。
    const wrapper = mount(ModelPriceCard, {
      props: { ...props, ratio: 0.12, ours: { ...props.ours, input: 0 } }
    })
    const text = wrapper.get('[data-testid="model-ratio"]').text()
    expect(text).toBe('0.12x')
    expect(text).not.toContain('0x')
  })

  it('只给价格不给 ratio：倍率照样按两个输入价算出来', () => {
    // ratio 只是兜底，缺省时不该影响「能算就算」这条路。
    const wrapper = mount(ModelPriceCard, {
      props: { model: 'x', platform: 'OPENAI', ours: { ...props.ours }, official: { ...props.official } }
    })
    expect(wrapper.get('[data-testid="model-ratio"]').text()).toBe('0.768x')
  })

  it('渲染两个价格框，本站价在前、官方价在后', () => {
    const wrapper = mount(ModelPriceCard, { props })
    const ours = wrapper.get('[data-testid="price-ours"]')
    const official = wrapper.get('[data-testid="price-official"]')
    expect(ours.text()).toContain('本站售价')
    expect(ours.text()).toContain('$0.96')
    expect(official.text()).toContain('官方售价')
    expect(official.text()).toContain('$1.25')
    // 本站价的标题必须是绿色强调，官方价的标题必须是灰的
    expect(ours.html()).toContain('text-emerald-600')
    expect(official.html()).toContain('text-gray-400')
    // 官方价的数字要比本站价小一档，不能抢视觉
    expect(ours.get('[data-testid="price-ours-input"]').classes()).toContain('text-[13px]')
    expect(official.get('[data-testid="price-official-input"]').classes()).toContain('text-[12px]')
  })

  it('第二排和第三排也把本站/官方并排放着', () => {
    const wrapper = mount(ModelPriceCard, { props })
    expect(wrapper.get('[data-testid="price-ours-cache12h"]').text()).toBe('$2.4')
    expect(wrapper.get('[data-testid="price-official-cache12h"]').text()).toBe('$3')
    expect(wrapper.get('[data-testid="price-ours-cache-read"]').text()).toBe('$0.048')
    expect(wrapper.get('[data-testid="price-official-cache-read"]').text()).toBe('$0.06')
    expect(wrapper.get('[data-testid="price-ours-output"]').text()).toBe('$4.8')
    expect(wrapper.get('[data-testid="price-official-output"]').text()).toBe('$6')
  })

  it('两个价格框里都保留截图那五项指标：输入 / 缓存创建 / 缓存创建 12h / 缓存输入 / 输出', () => {
    // 2026-11-23 主人看图后明确要求「售价那里还是要保留截图中的信息」：
    // 每个指标一个格子、标签在上价格在下。这条测试就是把这个要求钉死，
    // 以后谁把标签删了、或者又改回「一行文字」的紧凑排法，这里会先红。
    const wrapper = mount(ModelPriceCard, { props })
    const metrics = ['输入', '缓存创建', '缓存创建 12h', '缓存输入', '输出']
    for (const box of ['price-ours', 'price-official']) {
      const text = wrapper.get(`[data-testid="${box}"]`).text()
      for (const label of metrics) {
        expect(text, `${box} 缺了「${label}」这一格`).toContain(label)
      }
    }
    // 两个框里的数字都要在，不能只留标签
    expect(wrapper.get('[data-testid="price-ours-cache-write"]').text()).toBe('$1.2')
    expect(wrapper.get('[data-testid="price-official-cache-write"]').text()).toBe('$1.5')
  })

  it('保留四位小数：0.2225 不能被截成 0.22', () => {
    // 截图里缓存创建有 0.2225、缓存输入有 0.0089 这种四位数。
    // 按「两位小数」截会把 0.2225 写成 $0.22，客户会以为我们算错钱。
    const wrapper = mount(ModelPriceCard, {
      props: {
        ...props,
        official: { input: 0.178, cacheWrite: 0.2225, cacheWrite12h: 0.445, cacheRead: 0.0089, output: 0.89 }
      }
    })
    expect(wrapper.get('[data-testid="price-official-cache-write"]').text()).toBe('$0.2225')
    expect(wrapper.get('[data-testid="price-official-cache-read"]').text()).toBe('$0.0089')
    expect(wrapper.get('[data-testid="price-official-input"]').text()).toBe('$0.178')
    expect(wrapper.get('[data-testid="price-official-output"]').text()).toBe('$0.89')
  })

  it('健康条挂在价格上方：DOM 里健康条出现在价格框之前', () => {
    const wrapper = mount(ModelPriceCard, { props })
    const html = wrapper.html()
    expect(html.indexOf('model-health-bar')).toBeGreaterThan(-1)
    expect(html.indexOf('model-health-bar')).toBeLessThan(html.indexOf('price-ours'))
    // 分隔线是虚线，把来源信息和价格分开
    expect(html).toContain('border-dashed')
  })

  it('未知档：不画竖条，成功率显示「—」，健康行写「暂无采样」', () => {
    const wrapper = mount(ModelPriceCard, {
      props: { ...props, health: 'unknown', successRate: null, probes: null }
    })
    expect(wrapper.find('[data-testid="model-probe-dots"]').exists()).toBe(false)
    // 2026-11-24：徽章右边的「未采集」按主人要求删掉了（那一行什么都不留），
    // 「没采到」这件事现在由健康行自己说（灰虚线空框 +「暂无采样」+「—」药丸）。
    expect(wrapper.text()).toContain('暂无采样')
    expect(wrapper.get('[data-testid="model-health-rate"]').text()).toBe('—')
  })

  it('异常档：竖条里会出现红条（颜色按每一根自己的结果来）', () => {
    const wrapper = mount(ModelPriceCard, { props: { ...props, health: 'critical', successRate: 63.5 } })
    expect(wrapper.get('[data-testid="model-probe-dots"]').html()).toContain('bg-red-500')
  })

  it('头部一行三段：徽章 + 模型名 + 倍率（「最低价」已删，模型名和倍率搬上来）', () => {
    const wrapper = mount(ModelPriceCard, { props })
    const badgeRow = wrapper
      .get('[data-testid="model-platform-badge"]')
      .element.parentElement as HTMLElement
    expect(badgeRow.textContent).toContain('@OPENAI')
    // 2026-12-10 主人：「把该标识对应右侧『最低价』去掉，然后把模型名和对应的倍率放过去」
    expect(badgeRow.textContent).not.toContain('最低价')
    expect(badgeRow.textContent).toContain('gpt-6.2-astra')
    expect(badgeRow.textContent).toContain('0.768x')
    expect(badgeRow.querySelector('[data-testid="model-probe-dots"]')).toBeNull()

    // 竖条在健康行里，而且是「竖着的长方形」：等分宽 × 14px 高、rounded-[1px]
    const health = wrapper.get('[data-testid="model-health-bar"]')
    expect(health.find('[data-testid="model-probe-dots"]').exists()).toBe(true)
    const bars = health.findAll('[data-testid="model-probe-dots"] span')
    expect(bars).toHaveLength(4)
    expect(bars[0].classes()).toContain('flex-1')
    expect(bars[0].classes()).toContain('h-3.5')
    expect(bars[0].classes()).toContain('rounded-[1px]')
  })

  it('没有 probes：健康行一根色条都不画，只剩灰虚线空框（不许拿样本数造点）', () => {
    const wrapper = mount(ModelPriceCard, { props: { ...props, probes: null } })
    expect(wrapper.find('[data-testid="model-probe-dots"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="model-health-track"]').classes()).toContain('border-dashed')
    // 但成功率药丸照旧显示后端给的数字
    expect(wrapper.get('[data-testid="model-health-rate"]').text()).toBe('99.2%')
  })

  it('底部：Ultra Fast 倍率和「也支持该模型的分组」胶囊', () => {
    const wrapper = mount(ModelPriceCard, { props })
    expect(wrapper.get('[data-testid="ultrafast-ratio"]').text()).toBe('3x')
    const chips = wrapper.findAll('[data-testid="alt-group-chip"]')
    expect(chips).toHaveLength(1)
    expect(chips[0].text()).toBe('科研专用 · 0.5x')
  })

  it('订阅型（月卡）胶囊有区分：虚线边 + 「月卡」小签；普通分组不受影响', () => {
    const wrapper = mount(ModelPriceCard, {
      props: {
        ...props,
        altGroups: [
          { name: 'codex-官方0.3折', ratio: 0.3 },
          { name: '月卡-引流-$10', ratio: 1, subscription: true },
        ],
      },
    })
    const chips = wrapper.findAll('[data-testid="alt-group-chip"]')
    expect(chips).toHaveLength(2)

    // 普通按量分组：实线边、没有「月卡」签 —— 既有这张卡的样子一点没变
    expect(chips[0].classes()).not.toContain('border-dashed')
    expect(chips[0].find('[data-testid="alt-group-chip-subscription"]').exists()).toBe(false)
    expect(chips[0].text()).toBe('codex-官方0.3折 · 0.3x')

    // 订阅型：虚线边 + 「月卡」小签。克制做法 —— 不加新色相，颜色留给健康档位和本站售价
    expect(chips[1].classes()).toContain('border-dashed')
    expect(chips[1].find('[data-testid="alt-group-chip-subscription"]').text()).toBe('月卡')
    expect(chips[1].text()).toContain('月卡-引流-$10 · 1x')
  })

  it('没给价格时显示「—」，不能显示成 $0', () => {
    const wrapper = mount(ModelPriceCard, { props: { model: 'x', platform: 'OPENAI' } })
    expect(wrapper.get('[data-testid="price-ours-input"]').text()).toBe('—')
    expect(wrapper.text()).not.toContain('$0')
  })

  it('showHealth=false：分隔线和健康条整行都不画，也不写「未采集」', () => {
    // 广场页的渠道健康总开关关着时走这条路：没有数据源，
    // 画灰条或写「未采集」都会让人以为我们采集坏了。
    const wrapper = mount(ModelPriceCard, { props: { ...props, showHealth: false } })
    expect(wrapper.find('[data-testid="model-health-bar"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('未采集')
    // 开关只管健康条那一行，价格照常显示
    expect(wrapper.get('[data-testid="price-ours-input"]').text()).toBe('$0.96')
  })

  it('showHealth 不传时默认照画健康条（预览页和既有用法一行都不用改）', () => {
    const wrapper = mount(ModelPriceCard, { props })
    expect(wrapper.find('[data-testid="model-health-bar"]').exists()).toBe(true)
  })

  it('健康条窗口文案可覆盖：数据是近 7 天就不能还写「近 24 小时」', () => {
    const wrapper = mount(ModelPriceCard, { props: { ...props, healthWindowLabel: '近 7 天' } })
    const bar = wrapper.get('[data-testid="model-health-bar"]')
    expect(bar.text()).toContain('近 7 天')
    // 悬停说明跟着一起改，别一个说 7 天一个说 24 小时
    expect(bar.attributes('title')).toContain('近 7 天')
  })

  it('多档：tierCount ≥ 2 才挂「共 N 档」小胶囊，title 给全档明细', () => {
    const wrapper = mount(ModelPriceCard, {
      props: { ...props, tierCount: 2, tierTooltip: '≤272K：输入 $5.00 / 输出 $30.00' }
    })
    const chip = wrapper.get('[data-testid="tier-count-chip"]')
    expect(chip.text()).toBe('共 2 档 · 按上下文长度')
    expect(chip.attributes('title')).toContain('≤272K')
    // 只有一档（或者压根没传）时不该出现这枚胶囊
    const single = mount(ModelPriceCard, { props: { ...props, tierCount: 1 } })
    expect(single.find('[data-testid="tier-count-chip"]').exists()).toBe(false)
  })

  it('计费方式胶囊：按次 / 按图模型五个价目格都是「—」，必须挂一枚说明计费方式', () => {
    // 不挂的话用户会以为「价格丢了」—— 实际是不按 token 算。
    const wrapper = mount(ModelPriceCard, { props: { ...props, billingLabel: '按次计费' } })
    expect(wrapper.get('[data-testid="billing-mode-chip"]').text()).toBe('按次计费')
    // token 计费（不传）时不挂：没有「方式」这回事，画了是噪音
    expect(mount(ModelPriceCard, { props }).find('[data-testid="billing-mode-chip"]').exists()).toBe(false)
  })

  it('分时倍率胶囊：挂上时 shows 文案与时段明细，不挂时不出现', () => {
    const wrapper = mount(ModelPriceCard, {
      props: {
        ...props,
        timePricingLabel: '分时价 · 2 段',
        timePricingTooltip: '00:30–08:30 ×0.5\n20:00–23:00 ×1.5'
      }
    })
    const chip = wrapper.get('[data-testid="time-pricing-chip"]')
    expect(chip.text()).toBe('分时价 · 2 段')
    expect(chip.attributes('title')).toContain('00:30–08:30 ×0.5')
    expect(chip.attributes('title')).toContain('20:00–23:00 ×1.5')
    expect(mount(ModelPriceCard, { props }).find('[data-testid="time-pricing-chip"]').exists()).toBe(false)
  })

  it('三枚胶囊同一行：多档 / 分时价 / 计费方式可以同时挂，互不挤出价格框', () => {
    const wrapper = mount(ModelPriceCard, {
      props: {
        ...props,
        tierCount: 2,
        tierTooltip: '≤272K',
        billingLabel: '按次计费',
        timePricingLabel: '分时价 · 1 段',
        timePricingTooltip: '00:30–08:30 ×0.5'
      }
    })
    const row = wrapper.get('[data-testid="tier-count-chip"]').element.parentElement as HTMLElement
    expect(row.querySelector('[data-testid="time-pricing-chip"]')).not.toBeNull()
    expect(row.querySelector('[data-testid="billing-mode-chip"]')).not.toBeNull()
    // 价格框还在，胶囊只是加在一行里，不替代价格
    expect(wrapper.find('[data-testid="price-ours"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="price-official"]').exists()).toBe(true)
  })
})

describe('ModelPriceCard —— 分档输出 / 生图卡（2026-12-10 主人要求）', () => {
  it('tierRows ≥2 时把每一档摊开在卡面上（不再只靠悬停）', () => {
    const wrapper = mount(ModelPriceCard, {
      props: {
        ...props,
        tierCount: 2,
        tierTooltip: '≤272K：输入 $0.10 / 输出 $0.50',
        tierRows: [
          { label: '≤272K', input: 0.1, output: 0.5 },
          { label: '>272K', input: 0.2, output: 0.75 }
        ]
      }
    })
    const rows = wrapper.findAll('[data-testid="tier-row"]')
    expect(rows).toHaveLength(2)
    expect(rows[0].text()).toContain('≤272K')
    expect(rows[0].text()).toContain('$0.1')
    expect(rows[0].text()).toContain('$0.5')
    expect(rows[1].text()).toContain('>272K')
    expect(rows[1].text()).toContain('$0.75')
    // 标题在（默认中文，Pro 页会按语言覆盖）
    expect(wrapper.get('[data-testid="tier-rows"]').text()).toContain('分档输出')
  })

  it('只有一档时不画分档块（单档的 ≤1M 是噪音）', () => {
    const wrapper = mount(ModelPriceCard, {
      props: { ...props, tierRows: [{ label: '≤1M', input: 1, output: 2 }] }
    })
    expect(wrapper.find('[data-testid="tier-rows"]').exists()).toBe(false)
  })

  it('showOfficial=false：官方售价框整块不画（生图卡）', () => {
    const wrapper = mount(ModelPriceCard, { props: { ...props, showOfficial: false } })
    expect(wrapper.find('[data-testid="price-official"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('官方售价')
    // 本站售价照旧
    expect(wrapper.get('[data-testid="price-ours-input"]').text()).toBe('$0.96')
  })

  it('计价单位换到「本站售价」标题行右侧（头部合并后仍要写单位）', () => {
    const wrapper = mount(ModelPriceCard, { props })
    const unit = wrapper.get('[data-testid="price-unit"]')
    expect(unit.text()).toBe('每 1M tokens')
    // 它必须在本站售价那个框里，不能又飘回头部
    expect(wrapper.get('[data-testid="price-ours"]').text()).toContain('每 1M tokens')
  })

  /*
    2026-12-12 主人改生图卡：
      · 计费方式胶囊「按图片计费」→「按次计费」（由 Pro 页传 billingLabel，卡片只负责显示）；
      · 「本站售价」的单位跟着格子里的数走 —— 生图那一格是每次实付，不是每 1M tokens；
      · 倍率不再从「本站输入 ÷ 官方输入」推（输入是每次实付、官方是 token 单价，量纲不同）。
    这三条钉的是卡片的**通用能力**（传什么显示什么），生图的具体取值在 Pro 页用例里钉。
  */
  it('priceUnitLabel 可换单位；ratioFromPrices=false 时倍率用传进来的值，不自己除', () => {
    const wrapper = mount(ModelPriceCard, {
      props: {
        ...props,
        ratio: 0.03,
        showOfficial: false,
        priceUnitLabel: '每 次',
        ratioFromPrices: false
      }
    })
    expect(wrapper.get('[data-testid="price-unit"]').text()).toBe('每 次')
    // 0.96 ÷ 1.25 会算出 0.768x，这条必须拦住它
    expect(wrapper.get('[data-testid="model-ratio"]').text()).toBe('0.03x')
  })
})