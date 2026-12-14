import { defineComponent, h } from 'vue'

import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import IntelligenceCheckView, {
  ADMIN_TIMELINE_DAYS,
  adminTimelineWindowStart,
  buildAdminRunDays,
  startOfLocalDay
} from '@/views/admin/IntelligenceCheckView.vue'
import zhIntelligenceCheck from '@/i18n/locales/zh/admin/intelligenceCheck'

// 管理端 7 天时间轴的契约：
//   1) 分桶纯函数要按「本地自然日」分，今天永远是第一格，空的天也要占一格；
//   2) 页面必须真的画出 7 行（左列日期 / 中间竖线圆点 / 右侧当天结果），
//      没跑测的那天显示空文案；同一天多张卡不能被挤成一张。
// 纯函数从 .vue 的普通 <script> 块导出：<script setup> 里的东西没法被单测 import。

const { listPublicRuns, getPublicArtifact, listAccounts, listRuns, getArtifact } = vi.hoisted(() => ({
  listPublicRuns: vi.fn(),
  getPublicArtifact: vi.fn(),
  listAccounts: vi.fn(),
  listRuns: vi.fn(),
  getArtifact: vi.fn()
}))

const authState = vi.hoisted(() => ({ isAdmin: true }))
const i18nBridge = vi.hoisted(() => ({ messages: undefined as unknown }))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: { list: listAccounts },
    intelligenceCheck: {
      listRuns,
      createRun: vi.fn(),
      reviewRun: vi.fn(),
      getArtifact
    }
  }
}))

vi.mock('@/api/intelligenceCheckPublic', () => ({
  intelligenceCheckPublicAPI: { listPublicRuns, getPublicArtifact }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    get isAdmin() {
      return authState.isAdmin
    }
  })
}))

const AppLayoutStub = defineComponent({
  name: 'AppLayout',
  setup: (_props, { slots }) => () => h('main', slots.default?.())
})

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  setup: (_props, { slots }) => () => h('div', slots.default?.())
})

const IconStub = defineComponent({
  name: 'Icon',
  props: { name: { type: String, required: false } },
  setup: () => () => h('i')
})

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  type Messages = { [key: string]: string | Messages }
  const translate = (key: string, params?: Record<string, unknown>) => {
    let node: string | Messages | undefined = i18nBridge.messages as Messages | undefined
    for (const part of key.replace(/^admin\./, '').split('.')) {
      node = typeof node === 'string' ? undefined : node?.[part]
    }
    if (typeof node !== 'string') return key
    if (!params) return node
    return Object.entries(params).reduce(
      (text, [name, value]) => text.replaceAll(`{${name}}`, String(value)),
      node
    )
  }
  return { ...actual, useI18n: () => ({ t: translate }) }
})

i18nBridge.messages = zhIntelligenceCheck

// 本地自然日：时间轴按浏览器本地时区分桶，所以测试数据也一律用本地时间构造，
// 不写死 UTC 字符串（否则换个时区跑就红）。
const localTime = (dayOffset: number, hour: number, minute = 0) => {
  const date = new Date()
  date.setDate(date.getDate() - dayOffset)
  date.setHours(hour, minute, 0, 0)
  return date
}

const localIso = (dayOffset: number, hour: number, minute = 0) =>
  localTime(dayOffset, hour, minute).toISOString()

const formatDayLabel = (date: Date) =>
  `${String(date.getMonth() + 1).padStart(2, '0')}-${String(date.getDate()).padStart(2, '0')}`

describe('管理端 7 天分桶（纯函数）', () => {
  // 固定「现在」：2026-11-26 15:30（本地时区），让断言不依赖跑测试的钟点。
  const now = new Date(2026, 10, 26, 15, 30, 0, 0)
  const at = (dayOffset: number, hour: number, minute = 0) => {
    const date = new Date(2026, 10, 26, 0, 0, 0, 0)
    date.setDate(date.getDate() - dayOffset)
    date.setHours(hour, minute, 0, 0)
    return date.toISOString()
  }
  const run = (id: number, createdAt: string) => ({ id, created_at: createdAt })

  it('永远返回 7 个自然日，今天排第一个且 7 天互不相同', () => {
    const days = buildAdminRunDays([], now)

    expect(days).toHaveLength(ADMIN_TIMELINE_DAYS)
    expect(ADMIN_TIMELINE_DAYS).toBe(7)
    expect(days[0].key).toBe(startOfLocalDay(now).getTime())
    // 7 个键必须正好是 7 个不同的自然日，且从今天开始倒序。
    const distinct = new Set(days.map(day => day.key))
    expect(distinct.size).toBe(7)
    for (let index = 1; index < days.length; index += 1) {
      expect(days[index].key).toBeLessThan(days[index - 1].key)
    }
  })

  it('窗口起点是本地今天 00:00 往前推 6 天', () => {
    const start = adminTimelineWindowStart(now)
    const expected = new Date(2026, 10, 20, 0, 0, 0, 0)
    expect(start.getTime()).toBe(expected.getTime())
    // 窗口内的记录必须落在 7 个桶里，第 7 天 00:00 这一刻算在窗口内。
    const days = buildAdminRunDays([run(1, at(6, 0, 0))], now)
    expect(days[6].runs.map(item => item.id)).toEqual([1])
  })

  it('跨天按本地时区分桶：昨天 23:30 和今天 00:30 分别落在相邻两格', () => {
    const lateYesterday = run(1, at(1, 23, 30))
    const earlyToday = run(2, at(0, 0, 30))
    const days = buildAdminRunDays([lateYesterday, earlyToday], now)

    expect(days[0].runs.map(item => item.id)).toEqual([2])
    expect(days[1].runs.map(item => item.id)).toEqual([1])
  })

  it('窗口外的记录丢掉，同一天多条按创建时间倒序', () => {
    const days = buildAdminRunDays(
      [
        run(1, at(7, 12, 0)),
        run(2, at(0, 8, 0)),
        run(3, at(0, 11, 0)),
        run(4, at(0, 9, 30))
      ],
      now
    )

    // 第 8 天（窗口外）不出现。
    expect(days.flatMap(day => day.runs.map(item => item.id))).not.toContain(1)
    // 今天这一格里按时间倒序：11:00 > 09:30 > 08:00。
    expect(days[0].runs.map(item => item.id)).toEqual([3, 4, 2])
  })

  it('created_at 解析不出来时跳过，不会把记录塞进今天', () => {
    const days = buildAdminRunDays([run(1, 'not-a-date'), run(2, at(0, 10, 0))], now)
    expect(days[0].runs.map(item => item.id)).toEqual([2])
  })
})

describe('管理端 7 天竖线时间轴（页面渲染）', () => {
  const accountA = { id: 37, name: 'openai-账号1', extra: { intelligence_check_enabled: true } }
  const accountB = { id: 38, name: 'openai-账号2', extra: { intelligence_check_enabled: true } }

  const baseRun = {
    status: 'completed',
    verdict: 'unknown',
    model_id: 'glm-5.3-flashx',
    reasoning_effort: 'xhigh',
    has_html: true,
    html_bytes: 120,
    latency_ms: 1000,
    reviewed_at: null
  }

  // 今天同一个账号两条（验证「同一天多张卡」+「同账号不会并成一张」），
  // 昨天另一个账号一条；其余 5 天是空的。
  const runs = [
    { ...baseRun, id: 11, account_id: 37, created_at: localIso(0, 9, 0) },
    { ...baseRun, id: 12, account_id: 37, created_at: localIso(0, 8, 0) },
    { ...baseRun, id: 13, account_id: 38, created_at: localIso(1, 10, 0) }
  ]

  async function mountView() {
    const wrapper = mount(IntelligenceCheckView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: IconStub
        }
      }
    })
    await flushPromises()
    return wrapper
  }

  // 每个用例都重新摆一遍 mock：分页用例会排队多个 mockResolvedValueOnce，
  // 不重置会漏到下一个用例里。
  beforeEach(() => {
    listAccounts.mockReset()
    listRuns.mockReset()
    getArtifact.mockReset()
  })

  async function mountAdminView() {
    authState.isAdmin = true
    listAccounts.mockResolvedValue({
      items: [accountA, accountB],
      total: 2,
      page: 1,
      page_size: 200,
      pages: 1
    })
    listRuns.mockResolvedValue({
      items: runs,
      total: runs.length,
      page: 1,
      page_size: 200,
      pages: 1
    })
    getArtifact.mockResolvedValue('')
    return mountView()
  }

  it('画出 7 行，今天在第一行，空的那天显示空文案', async () => {
    const wrapper = await mountAdminView()
    const rows = wrapper.findAll('[data-testid="intelligence-check-timeline-day"]')

    expect(rows).toHaveLength(7)
    // 今天这一行：日期是今天，并且标了「今天」。
    const firstRow = rows[0]
    expect(firstRow.find('[data-testid="intelligence-check-day-date"]').text()).toBe(
      formatDayLabel(new Date())
    )
    expect(firstRow.text()).toContain('今天')
    // 最后一行不是今天。
    expect(rows[6].text()).not.toContain('今天')

    // 今天 2 张卡、昨天 1 张卡，剩下 5 天是空文案（每天一行）。
    expect(firstRow.findAll('article')).toHaveLength(2)
    expect(rows[1].findAll('article')).toHaveLength(1)
    const emptyRows = wrapper.findAll('[data-testid="intelligence-check-day-empty"]')
    expect(emptyRows).toHaveLength(5)
    expect(emptyRows[0].text()).toBe('这天没有跑测记录')
    // 文案是真中文，不是回显的 key 原文。
    expect(wrapper.text()).not.toContain('admin.intelligenceCheck')

    wrapper.unmount()
  })

  it('卡片按 run.id 立键：同一账号的两天各一张卡，作品缓存键不会串', async () => {
    const wrapper = await mountAdminView()
    const rows = wrapper.findAll('[data-testid="intelligence-check-timeline-day"]')
    const articles = rows.flatMap(row => row.findAll('article'))

    // 三张卡对应三条 run，run id 就是缓存键，必须逐张不同。
    expect(articles.map(article => article.attributes('data-run-id'))).toEqual(['11', '12', '13'])

    wrapper.unmount()
  })

  // 7 天窗口不能只靠 page_size=200 一页装下：每账号最多留 20 条，账号一多就超过一页。
  // 这个用例锁住「翻页 + 请求带 since」这两个契约，否则页面上会静默少掉日子。
  it('按 run 翻页取 7 天数据：请求带 since，翻到不足一页就收工', async () => {
    authState.isAdmin = true
    listAccounts.mockResolvedValue({
      items: [accountA],
      total: 1,
      page: 1,
      page_size: 200,
      pages: 1
    })
    // 第 1 页满 200 条（还得往下翻），第 2 页只有 2 条（见底，收工）。
    const fullPage = Array.from({ length: 200 }, (_item, index) => ({
      ...baseRun,
      id: 1000 + index,
      account_id: 37,
      has_html: false,
      created_at: localIso(0, 9, 0)
    }))
    listRuns
      .mockResolvedValueOnce({ items: fullPage, total: 202, page: 1, page_size: 200, pages: 2 })
      .mockResolvedValueOnce({ items: [runs[1], runs[2]], total: 202, page: 2, page_size: 200, pages: 2 })
    getArtifact.mockResolvedValue('')

    const wrapper = await mountView()

    // since 必须是「本地今天 00:00 往前推 6 天」：窗口边界只该有一个来源。
    const expectedSince = adminTimelineWindowStart(new Date()).toISOString()
    const calls = listRuns.mock.calls.map(call => call[0] as Record<string, unknown>)
    expect(calls[0].page).toBe(1)
    expect(calls[0].page_size).toBe(200)
    expect(calls[0].since).toBe(expectedSince)
    // 第一页满 200 条 → 继续翻第二页；第二页不足 200 条 → 收工。
    expect(calls).toHaveLength(2)
    expect(calls[1].page).toBe(2)
    expect(calls[1].since).toBe(expectedSince)

    wrapper.unmount()
  })

  // 后端按 created_at 倒序：整页都早于 since 时，后面的页只会更早，必须立刻停，
  // 否则一旦窗口参数没生效（比如后端不认 since）就会把历史一页页全拉下来。
  it('整页都早于 since 时立刻停止翻页', async () => {
    authState.isAdmin = true
    listAccounts.mockResolvedValue({
      items: [accountA],
      total: 1,
      page: 1,
      page_size: 200,
      pages: 1
    })
    const oldPage = Array.from({ length: 200 }, (_item, index) => ({
      ...baseRun,
      id: 2000 + index,
      account_id: 37,
      has_html: false,
      created_at: localIso(30, 9, 0)
    }))
    listRuns.mockResolvedValue({ items: oldPage, total: 400, page: 1, page_size: 200, pages: 2 })
    getArtifact.mockResolvedValue('')

    const wrapper = await mountView()

    expect(listRuns).toHaveBeenCalledTimes(1)
    // 窗口外的记录一条都不上墙：7 行全是空文案。
    expect(wrapper.findAll('[data-testid="intelligence-check-day-empty"]')).toHaveLength(7)

    wrapper.unmount()
  })

  /*
    2026-12-12 主人：「出问题之后把报错发给管理员即可」。
    error_code / error_message 早在迁移 243 就入库、管理接口也一直在下发，但页面从来没渲染过，
    于是「执行失败」背后到底是超时、截断还是没配模型，只能去库里翻。这条钉的就是那一行。
  */
  it('失败记录把后端报错显示在卡面上（人话 + 原文摘要，悬停看全文）', async () => {
    authState.isAdmin = true
    listAccounts.mockResolvedValue({
      items: [accountA],
      total: 1,
      page: 1,
      page_size: 200,
      pages: 1
    })
    const failed = {
      ...baseRun,
      id: 21,
      account_id: 37,
      status: 'failed',
      verdict: 'fail',
      has_html: false,
      html_bytes: 0,
      error_code: 'PELICAN_TIMEOUT',
      error_message: 'API returned 503: {"error":{"type":"smart_route_no_active_candidate"}}',
      created_at: localIso(0, 7, 0)
    }
    listRuns.mockResolvedValue({ items: [failed], total: 1, page: 1, page_size: 200, pages: 1 })
    getArtifact.mockResolvedValue('')

    const wrapper = await mountView()

    const line = wrapper.get('[data-testid="intelligence-check-error"]')
    expect(line.text()).toContain('失败原因')
    // 错误码翻成人话（不是直接把 PELICAN_TIMEOUT 甩给管理员）
    expect(line.text()).toContain('上游超时')
    // 上游原文摘要也在，截断不截掉关键信息
    expect(line.text()).toContain('smart_route_no_active_candidate')
    // 悬停给全文与原码，排查要用
    expect(line.attributes('title')).toContain('PELICAN_TIMEOUT')
    expect(line.attributes('title')).toContain('API returned 503')

    wrapper.unmount()
  })

  it('成功的记录不渲染失败原因那一行', async () => {
    const wrapper = await mountAdminView()
    expect(wrapper.find('[data-testid="intelligence-check-error"]').exists()).toBe(false)
    wrapper.unmount()
  })
})
