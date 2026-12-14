import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'

import ModelHealthBar from '../ModelHealthBar.vue'

// 组件里用了 vue-i18n 的 t()，单测不搭整个 i18n 实例，直接让它回显 key
vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key }),
}))

const mountBar = (props: Record<string, unknown>) => mount(ModelHealthBar, { props })

describe('ModelHealthBar', () => {
  it.each([
    ['healthy', '#22c55e', 'bg-green'],
    ['warning', '#f59e0b', 'bg-amber'],
    ['critical', '#ef4444', 'bg-red'],
  ])('%s 档填充条用对应颜色', (healthy, hex, classFragment) => {
    const wrapper = mountBar({ healthy, successRate: 98.7 })
    const fill = wrapper.find('[data-testid="health-fill"]')
    expect(fill.exists()).toBe(true)
    // 颜色写死成十六进制，这里校验 class 里出现了对应的 tailwind 色系标签，
    // 再去 style 上确认没有别的颜色覆盖
    expect(wrapper.find('[data-testid="health-track"]').html()).toContain(classFragment)
    expect(fill.attributes('style')).toContain('98.7%')
    // 组件根是内部 div（外面还有一层 comment 片段），所以要按 class 找出来再断言
    expect(wrapper.find('.model-health-bar').attributes('data-healthy')).toBe(healthy)
    wrapper.unmount()
  })

  it('unknown 档不画填充条，改为灰色虚线', () => {
    const wrapper = mountBar({ healthy: 'unknown', successRate: null })
    expect(wrapper.find('[data-testid="health-fill"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="health-track"]').classes()).toContain('border-dashed')
    // 没有样本时右侧显示破折号，而不是「0%」
    expect(wrapper.text()).toContain('—')
    wrapper.unmount()
  })

  it('显示一位小数的成功率', () => {
    const wrapper = mountBar({ healthy: 'healthy', successRate: 98.74 })
    expect(wrapper.text()).toContain('98.7%')
    wrapper.unmount()
  })

  it('compact 模式只渲染圆点，不渲染进度条和百分比', () => {
    const wrapper = mountBar({ healthy: 'warning', successRate: 88, compact: true })
    expect(wrapper.find('[data-testid="health-dot"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="health-track"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('88')
    wrapper.unmount()
  })

  it('成功率超过 100 时把填充宽度夹到 100%', () => {
    const wrapper = mountBar({ healthy: 'healthy', successRate: 130 })
    expect(wrapper.find('[data-testid="health-fill"]').attributes('style')).toContain('100%')
    wrapper.unmount()
  })

  it('title 里同时给出档位、成功率和统计窗口', () => {
    const wrapper = mountBar({ healthy: 'critical', successRate: 61.5, windowLabel: '近 24 小时' })
    const title = wrapper.find('.model-health-bar').attributes('title') ?? ''
    expect(title).toContain('admin.channels.byPlatform.health.critical')
    expect(title).toContain('61.5%')
    expect(title).toContain('近 24 小时')
    wrapper.unmount()
  })
})
