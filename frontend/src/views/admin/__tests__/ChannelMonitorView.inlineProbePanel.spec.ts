/**
 * 「点了哪一行，模型表格就展开在哪一行的下面」。
 *
 * 主人 2026-11-24 报的现象：点 Claude 那行的模型名，展开的探测表格出现在 Claude 和
 * deepseek 中间 —— 因为那时候整张表是公共 DataTable（带虚拟滚动），展开内容只能挂在
 * 列表最下面，看起来就卡在两行之间。
 * 这份用例就把「面板必须紧跟在所属数据行后面」这件事钉住：
 * 断言 probe-panel-row 的 previousElementSibling（前一个兄弟节点）就是那一行。
 */
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import ChannelMonitorView from '@/views/admin/ChannelMonitorView.vue'

const { listMonitors } = vi.hoisted(() => ({ listMonitors: vi.fn() }))

vi.mock('@/utils/featureFlags', () => ({
  isChannelMonitorV1Mode: () => true,
  isChannelMonitorV2Mode: () => false,
  getChannelMonitorMode: () => 'v1' as const,
}))

vi.mock('@/features/channel-monitor-v2/MonitorSettingsPanel.vue', () => ({
  default: { name: 'MonitorSettingsPanel', template: '<div data-testid="v2-settings" />' },
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    channelMonitor: {
      list: listMonitors,
      duplicate: vi.fn(),
      update: vi.fn(),
      runNow: vi.fn(),
      del: vi.fn(),
    },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

const AppLayoutStub = defineComponent({ template: '<main><slot /></main>' })
const TablePageLayoutStub = defineComponent({
  // 照真实 TablePageLayout 的插槽清单来：它只渲染 filters / table / pagination
  // 这三个具名插槽（页面把表格放在 #table 里，放成默认插槽浏览器里就是空白卡片）。
  template: '<section><slot name="filters" /><slot name="table" /><slot name="pagination" /></section>',
})
// 探针面板换成带标记的替身：真组件要连 store、要算健康条，这里只关心它被放在了哪个 DOM 位置。
const ProbePanelStub = defineComponent({
  props: { monitor: { type: Object, default: null } },
  template: '<div class="probe-panel-stub" data-test="probe-panel">{{ monitor?.name }}</div>',
})

function makeMonitor(overrides: Partial<ChannelMonitor> = {}): ChannelMonitor {
  return {
    id: 42,
    name: 'primary',
    provider: 'openai',
    api_mode: 'chat_completions',
    endpoint: 'https://api.example.com',
    api_key_masked: 'sk-t***',
    primary_model: 'gpt-4o-mini',
    extra_models: [],
    group_name: '',
    enabled: true,
    interval_seconds: 60,
    jitter_seconds: 0,
    last_checked_at: null,
    created_by: 1,
    created_at: '2026-07-16T00:00:00Z',
    updated_at: '2026-07-16T00:00:00Z',
    primary_status: '',
    primary_latency_ms: null,
    availability_7d: 0,
    extra_models_status: [],
    template_id: null,
    extra_headers: {},
    body_override_mode: 'off',
    body_override: null,
    check_mode: 'probe',
    account_id: null,
    ...overrides,
  }
}

// 顺序故意排成「Claude 在上面、deepseek 在中间」：主人截图里的那一屏就是这样，
// 如果面板还是挂在整张表下面，用例会直接抓到「面板不在 Claude 行后面」。
const claude = makeMonitor({ id: 1, name: 'Claude 官方', provider: 'anthropic', primary_model: 'claude-sonnet-4' })
const deepseek = makeMonitor({ id: 2, name: 'deepseek 直连', provider: 'deepseek', primary_model: 'deepseek-chat' })
const glm = makeMonitor({ id: 3, name: 'GLM 直连', provider: 'zhipu', primary_model: 'glm-4.6' })

function mountView() {
  return mount(ChannelMonitorView, {
    global: {
      stubs: {
        AppLayout: AppLayoutStub,
        TablePageLayout: TablePageLayoutStub,
        MonitorFiltersBar: true,
        Pagination: true,
        ConfirmDialog: true,
        EmptyState: true,
        HelpTooltip: true,
        Toggle: true,
        MonitorFormDialog: true,
        MonitorTemplateManagerDialog: true,
        MonitorRunResultDialog: true,
        MonitorPrimaryModelCell: true,
        MonitorModelProbePanel: ProbePanelStub,
        MonitorModelProbeDialog: true,
      },
    },
  })
}

describe('ChannelMonitorView 展开行紧跟在被点的那一行下面', () => {
  beforeEach(() => {
    localStorage.clear()
    listMonitors.mockReset()
    listMonitors.mockResolvedValue({
      items: [claude, deepseek, glm],
      total: 3,
      page: 1,
      page_size: 20,
      pages: 1,
    })
  })

  it('默认不展开：表格里没有探针面板行', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-test="probe-panel-row"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('点第一行（Claude）的模型名 → 面板紧跟 Claude 行，且在 deepseek 行之前', async () => {
    const wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-test="toggle-probe-1"]').trigger('click')

    const panelRow = wrapper.get('[data-test="probe-panel-row"]')
    const claudeRow = wrapper.get('[data-test="monitor-row-1"]')
    const deepseekRow = wrapper.get('[data-test="monitor-row-2"]')

    // 关键断言：展开的内容是 data 行的「下一个兄弟节点」→ 渲染出来就在它正下方
    expect(panelRow.element.previousElementSibling).toBe(claudeRow.element)
    // 反面断言：面板在 deepseek 行「前面」，不再是吊在整张表尾
    expect(panelRow.element.nextElementSibling).toBe(deepseekRow.element)
    expect(wrapper.get('[data-test="probe-panel"]').text()).toContain('Claude 官方')
    // 整个表体里只有这一块面板（同一时间只允许展开一个）
    expect(wrapper.findAll('[data-test="probe-panel-row"]')).toHaveLength(1)
    expect(claudeRow.get('[data-test="toggle-probe-1"]').attributes('aria-expanded')).toBe('true')
    wrapper.unmount()
  })

  it('点第二行（deepseek）→ 面板跟着换到 deepseek 行下面，Claude 行下不再有面板', async () => {
    const wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-test="toggle-probe-1"]').trigger('click')
    await wrapper.get('[data-test="toggle-probe-2"]').trigger('click')

    const panelRow = wrapper.get('[data-test="probe-panel-row"]')
    expect(panelRow.element.previousElementSibling).toBe(wrapper.get('[data-test="monitor-row-2"]').element)
    expect(panelRow.element.nextElementSibling).toBe(wrapper.get('[data-test="monitor-row-3"]').element)
    expect(wrapper.get('[data-test="probe-panel"]').text()).toContain('deepseek 直连')
    wrapper.unmount()
  })

  it('展开单元格跨满整行列数（8 列），不会把后面的列挤歪', async () => {
    const wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-test="toggle-probe-1"]').trigger('click')

    const cell = wrapper.get('[data-test="probe-panel-row"] td')
    expect(cell.attributes('colspan')).toBe('8')
    // 表头也是 8 列，两者对得上才不会错位
    expect(wrapper.findAll('thead th')).toHaveLength(8)
    wrapper.unmount()
  })

  it('再点一次同一个按钮 → 面板收起', async () => {
    const wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-test="toggle-probe-1"]').trigger('click')
    expect(wrapper.find('[data-test="probe-panel-row"]').exists()).toBe(true)
    await wrapper.get('[data-test="toggle-probe-1"]').trigger('click')
    expect(wrapper.find('[data-test="probe-panel-row"]').exists()).toBe(false)
    wrapper.unmount()
  })
})