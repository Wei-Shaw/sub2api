import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import ModelHealthBar from '../ModelHealthBar.vue'

/**
 * 健康行单测。
 *
 * 第一组「四档颜色」：测的是四档颜色本身。颜色写在 class 上，所以直接查 class 里有没有
 * 对应的颜色关键字（emerald / amber / red / gray）。不写死完整 class 字符串，
 * 是因为排版微调（比如加个 ring）不该让测试变红 —— 只要颜色对得上就算通过。
 *
 * 第二组「成功率药丸与竖条色条」：2026-11-24 主人两轮反馈之后的护栏 ——
 *   · 第一轮「成功率展示不太明显」→ 数字必须是同色淡底药丸 + 14px 粗体；
 *   · 第二轮「把点阵搬到这一行、改成竖着的长方形」→ 状态点 + 人话 + 药丸 + 窗口在上面一行，
 *     竖条**只认 probes（真实逐次序列）**，没有 probes 一根都不画，unknown 档也永远不画；
 *   · 第三轮（2026-11-26）「检测的长方形由 16 个增加到 60 个」→ 上限 60 根（和后端
 *     plazaChannelHealthProbeLimit 对齐），条形从 3px 收窄到 2px，并单独占满整卡一行。
 * 三个老 testid（model-health-track / model-health-fill / model-probe-dots）位置搬到了竖条上、
 * 名字一个没改；断言一条没删，只把「6px 横条 + 按成功率撑开的填充」那几条改成竖条口径
 * （逐条说明见交接报告）。
 */

function mountBar(props: Record<string, unknown>) {
  return mount(ModelHealthBar, { props })
}

describe('ModelHealthBar', () => {
  it('健康档：绿点，成功率正常显示', () => {
    const wrapper = mountBar({ healthy: 'healthy', successRate: 99.2 })
    expect(wrapper.get('[data-testid="model-health-dot"]').classes()).toContain('bg-emerald-500')
    expect(wrapper.get('[data-testid="model-health-label"]').text()).toBe('渠道健康')
    expect(wrapper.get('[data-testid="model-health-rate"]').text()).toBe('99.2%')
    // 根元素前面有一段说明注释，attributes() 会先查到注释节点上，所以按 data-testid 定位根元素再查
    expect(wrapper.get('[data-testid="model-health-bar"]').attributes('data-health')).toBe('healthy')
  })

  it('降级档：黄点，文案换成「渠道波动」', () => {
    const wrapper = mountBar({ healthy: 'warning', successRate: 91.4 })
    expect(wrapper.get('[data-testid="model-health-dot"]').classes()).toContain('bg-amber-500')
    expect(wrapper.get('[data-testid="model-health-label"]').text()).toBe('渠道波动')
    // 黄档要让文字也带颜色，否则在一个白卡里根本看不见
    expect(wrapper.get('[data-testid="model-health-rate"]').classes()).toContain('text-amber-600')
  })

  it('异常档：红点，文案换成「渠道异常」', () => {
    const wrapper = mountBar({ healthy: 'critical', successRate: 63.5 })
    expect(wrapper.get('[data-testid="model-health-dot"]').classes()).toContain('bg-red-500')
    expect(wrapper.get('[data-testid="model-health-label"]').text()).toBe('渠道异常')
    expect(wrapper.get('[data-testid="model-health-rate"]').classes()).toContain('text-red-600')
  })

  it('未知档：灰点，成功率显示「—」而不是 0%', () => {
    const wrapper = mountBar({ healthy: 'unknown', successRate: null })
    expect(wrapper.get('[data-testid="model-health-dot"]').classes()).toContain('bg-gray-300')
    expect(wrapper.get('[data-testid="model-health-label"]').text()).toBe('暂无采样')
    // 0% 会被读成「全挂了」，未知必须是「—」
    expect(wrapper.get('[data-testid="model-health-rate"]').text()).toBe('—')
  })

  it('传了非法档位时兜底成未知，不炸', () => {
    const wrapper = mountBar({ healthy: 'something-new', successRate: null })
    expect(wrapper.get('[data-testid="model-health-bar"]').attributes('data-health')).toBe('unknown')
    expect(wrapper.get('[data-testid="model-health-dot"]').classes()).toContain('bg-gray-300')
  })

  it('label / windowLabel 可以被覆盖，windowLabel 传空串就不渲染', () => {
    const wrapper = mountBar({ healthy: 'healthy', successRate: 99, label: '自定义', windowLabel: '' })
    expect(wrapper.get('[data-testid="model-health-label"]').text()).toBe('自定义')
    expect(wrapper.text()).not.toContain('近 24 小时')
  })
})

/**
 * 2026-11-24 主人两轮反馈之后的护栏。
 *
 * 钉的是三件事：① 数字是「同色淡底药丸 + 加粗放大」；② 这一行现在只有一行，
 * 点阵搬进来变成竖着的长方形色条（3px × 14px、rounded-[1px]、条间 2px）；
 * ③ 竖条只认 probes 真实序列 —— 没有就一根都不画，unknown 更是永远不画。
 */
describe('ModelHealthBar —— 成功率药丸与竖条色条（点阵搬进来之后）', () => {
  it('绿档：数字是 emerald 淡底 + 14px 粗体；竖条按 probes 画，每根 2px × 14px', () => {
    const wrapper = mountBar({ healthy: 'healthy', successRate: 99.2, probes: ['h', 'h', 'h'] })
    const rate = wrapper.get('[data-testid="model-health-rate"]')
    expect(rate.classes()).toContain('bg-emerald-50')
    expect(rate.classes()).toContain('text-[14px]')
    expect(rate.classes()).toContain('font-bold')
    expect(rate.classes()).toContain('tabular-nums')
    expect(rate.classes()).toContain('text-emerald-700')

    // 原来那条 6px 横条被竖条取代了，所以轨道高度从 h-1.5(6px) 变成 h-3.5(14px)：
    // 轨道还是那个 model-health-track，只是形状跟着新规格走（这是本轮唯一改掉的一条既有断言）。
    const track = wrapper.get('[data-testid="model-health-track"]')
    expect(track.classes()).toContain('h-3.5')
    // 有逐次数据时轨道是**中性浅灰**，不是档位淡色。
    expect(track.classes()).toContain('bg-gray-50')
    const bars = wrapper.get('[data-testid="model-probe-dots"]').findAll('span')
    expect(bars).toHaveLength(3)
    // 2026-12-10：每根改成 flex-1 等分整条轨道（以前是固定 w-[2px] 贴右排，
    // 探到几次就只画多宽，左边永远空一截 —— 主人说「没把细长栏目填满」就是它）。
    expect(bars[0].classes()).toContain('flex-1')
    expect(bars[0].classes()).not.toContain('w-[2px]')
    expect(bars[0].classes()).toContain('h-3.5')
    expect(bars[0].classes()).toContain('rounded-[1px]')
    expect(bars[0].classes()).toContain('bg-emerald-500')
    // 统计窗口在第一行（图文那行）的最右边
    expect(wrapper.text()).toContain('近 24 小时')
  })

  it('灰档：药丸还是灰的、数字仍是「—」，而且一根色条都不画', () => {
    const wrapper = mountBar({ healthy: 'unknown', successRate: null })
    const rate = wrapper.get('[data-testid="model-health-rate"]')
    expect(rate.text()).toBe('—')
    expect(rate.classes()).toContain('bg-gray-100')
    expect(rate.classes()).not.toContain('bg-emerald-50')
    // 未知档只留灰虚线框：填一点点都会被读成「成功率很低」
    expect(wrapper.get('[data-testid="model-health-track"]').classes()).toContain('border-dashed')
    expect(wrapper.find('[data-testid="model-health-fill"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="model-probe-dots"]').exists()).toBe(false)
  })

  it('黄档 / 红档：每一根色条的颜色跟着它自己那一次的结果走，不串色', () => {
    const warning = mountBar({ healthy: 'warning', successRate: 91.4, probes: ['h', 'w'] })
    expect(warning.get('[data-testid="model-health-rate"]').classes()).toContain('bg-amber-50')
    const warnBars = warning.get('[data-testid="model-probe-dots"]').findAll('span')
    expect(warnBars[0].classes()).toContain('bg-emerald-500')
    expect(warnBars[1].classes()).toContain('bg-amber-500')

    const critical = mountBar({ healthy: 'critical', successRate: 63.5, probes: ['c', 'h'] })
    expect(critical.get('[data-testid="model-health-rate"]').classes()).toContain('bg-red-50')
    const critBars = critical.get('[data-testid="model-probe-dots"]').findAll('span')
    expect(critBars[0].classes()).toContain('bg-red-500')
    expect(critBars[1].classes()).toContain('bg-emerald-500')
  })

  it('没有 probes：一根色条都不画，轨道退成灰虚线空框（拿不到逐次序列就空着）', () => {
    // 这是本轮的核心：后端目前没有逐次序列，界面宁可空着，也不许拿样本数造一排假的。
    const wrapper = mountBar({ healthy: 'healthy', successRate: 99.2 })
    expect(wrapper.find('[data-testid="model-probe-dots"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="model-health-fill"]').exists()).toBe(false)
    const track = wrapper.get('[data-testid="model-health-track"]')
    expect(track.classes()).toContain('border-dashed')
    // 没有逐次数据也绝不能铺数据底（浅灰那条）：会被读成「这段时间样本都是好的」
    expect(track.classes()).not.toContain('bg-gray-50')
  })

  it('unknown 档：哪怕上游误给了一整排 probes 也一根都不画（没样本就是没样本）', () => {
    const wrapper = mountBar({ healthy: 'unknown', successRate: null, probes: ['h', 'h', 'c'] })
    expect(wrapper.find('[data-testid="model-probe-dots"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="model-health-track"]').classes()).toContain('border-dashed')
    expect(wrapper.get('[data-testid="model-health-rate"]').text()).toBe('—')
    expect(wrapper.html()).not.toContain('bg-red-500')
  })

  it('主契约是状态名：operational / degraded / error → 绿 / 黄 / 红（failed 也是红）', () => {
    const wrapper = mountBar({
      healthy: 'warning',
      successRate: 91.4,
      probes: ['operational', 'degraded', 'error']
    })
    const bars = wrapper.get('[data-testid="model-probe-dots"]').findAll('span')
    expect(bars).toHaveLength(3)
    expect(bars[0].classes()).toContain('bg-emerald-500')
    expect(bars[1].classes()).toContain('bg-amber-500')
    expect(bars[2].classes()).toContain('bg-red-500')
    // failed 与 error 都是失败
    const failed = mountBar({ healthy: 'critical', successRate: 63.5, probes: ['failed'] })
    expect(failed.get('[data-testid="model-probe-dots"]').findAll('span')[0].classes()).toContain('bg-red-500')
    // h / w / c 还能用（dev 预览页的简写），但后端契约是状态名
    const legacy = mountBar({ healthy: 'healthy', successRate: 99.2, probes: ['h', 'w', 'c'] })
    const legacyBars = legacy.get('[data-testid="model-probe-dots"]').findAll('span')
    expect(legacyBars[0].classes()).toContain('bg-emerald-500')
    expect(legacyBars[1].classes()).toContain('bg-amber-500')
    expect(legacyBars[2].classes()).toContain('bg-red-500')
  })

  it('认不出来的值只让**那一根**变灰，其余照常画（后端加新状态不该让整排消失）', () => {
    const wrapper = mountBar({
      healthy: 'healthy',
      successRate: 99.2,
      probes: ['operational', 'brand-new-status', 'error', '']
    })
    const bars = wrapper.get('[data-testid="model-probe-dots"]').findAll('span')
    expect(bars).toHaveLength(4)
    expect(bars[0].classes()).toContain('bg-emerald-500')
    expect(bars[1].classes()).toContain('bg-gray-300')
    expect(bars[2].classes()).toContain('bg-red-500')
    // 空串 / null 元素同样按灰条处理，不影响别的
    expect(bars[3].classes()).toContain('bg-gray-300')
    const nullish = mountBar({ healthy: 'healthy', successRate: 99.2, probes: [null] })
    const nullBar = nullish.get('[data-testid="model-probe-dots"]').findAll('span')[0]
    expect(nullBar.classes()).toContain('bg-gray-300')
  })

  it('最多画 60 根（2026-11-26 由 16 提到 60）：超出的从最旧的那头裁，最新那根永远在最右', () => {
    // 70 根里只有最后一根是失败：截断后必须是 60 根，且红色那根还在最右
    const codes = Array.from({ length: 70 }, (_, i) => (i === 69 ? 'c' : 'h'))
    const wrapper = mountBar({ healthy: 'healthy', successRate: 99.2, probes: codes })
    const bars = wrapper.get('[data-testid="model-probe-dots"]').findAll('span')
    expect(bars).toHaveLength(60)
    expect(bars[bars.length - 1].classes()).toContain('bg-red-500')
    // 后端上限就是 60 根：正好 60 根时一根都不能裁
    const exactly = mountBar({
      healthy: 'healthy',
      successRate: 99.2,
      probes: Array.from({ length: 60 }, () => 'h'),
    })
    expect(exactly.get('[data-testid="model-probe-dots"]').findAll('span')).toHaveLength(60)
  })

  it('成功率是脏数据（130 / -5）时药丸照实写数字，绝不出 NaN / Infinity', () => {
    // 竖条的长度与成功率无关（画的是逐次结果），脏数据碰不到竖条结构；
    // 这里守住的是底线：药丸不会写出 NaN% / Infinity%（旧版守的是横条宽度夹在 0~100，
    // 横条已按主人要求删掉，所以那条断言改到药丸上，口径见交接报告）。
    const over = mountBar({ healthy: 'healthy', successRate: 130, probes: ['h'] })
    expect(over.get('[data-testid="model-health-rate"]').text()).toBe('130.0%')
    expect(over.get('[data-testid="model-probe-dots"]').findAll('span')).toHaveLength(1)
    expect(over.html()).not.toContain('NaN')
    const under = mountBar({ healthy: 'healthy', successRate: -5, probes: ['h'] })
    expect(under.get('[data-testid="model-health-rate"]').text()).toBe('-5.0%')
    expect(under.html()).not.toContain('Infinity')
  })

  it('「健康」档却缺数字时也写「—」，不留一个空药丸（药丸位置要固定）', () => {
    const wrapper = mountBar({ healthy: 'healthy', successRate: null })
    expect(wrapper.get('[data-testid="model-health-rate"]').text()).toBe('—')
  })
})
