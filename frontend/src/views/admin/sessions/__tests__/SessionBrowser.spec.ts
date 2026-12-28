import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, flushPromises, type VueWrapper } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createI18n } from 'vue-i18n'
import sessions from '@/i18n/locales/zh/admin/sessions'
import SessionBrowser from '../SessionBrowser.vue'
import SessionView from '../SessionView.vue'
import BodyTree from '../BodyTree.vue'
import {
  sessionsAPI,
  type RequestRow,
  type RequestDetail,
  type SessionPage
} from '@/api/admin/sessions'

const copy = vi.hoisted(() => vi.fn())
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: copy }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({
  default: { template: '<main><slot/></main>' }
}))
vi.mock('@/api/admin/sessions', () => ({
  sessionsAPI: {
    list: vi.fn(),
    traffic: vi.fn(),
    users: vi.fn(),
    detail: vi.fn(),
    history: vi.fn(),
    usage: vi.fn().mockResolvedValue({ items: [], pending: 0, catalog: {} }),
    prices: vi.fn().mockResolvedValue([])
  }
}))

const first = {
  id: 'a',
  label: 'S-1',
  user_id: 1,
  user: 'Person',
  key_name: 'key',
  client: 'Codex',
  latest: '2026-02-01T00:00:01Z',
  prompt: 'Show test',
  turns: 1,
  requests: 4,
  tools: 1,
  failures: 0,
  live: false
}
const page: SessionPage = {
  enabled: true,
  retention_days: 7,
  max_storage_mb: 1024,
  dropped: 0,
  more: true,
  items: [first, { ...first, id: 'b', label: 'S-2' }]
}
const request = (id: string, extra: Partial<RequestRow>): RequestRow =>
  ({
    id,
    started: '2026-02-01T00:00:0' + id + 'Z',
    session: 'a',
    model: 'alias',
    upstream_model: 'real',
    prompt: '',
    answer: '',
    tools: [],
    attempts: 1,
    input: 13,
    output: 5,
    cached: 3,
    duration_ms: 250,
    message_count: 2,
    ...extra
  }) as RequestRow
const history = [
  request('1', {
    prompt: 'Test question',
    answer: '**Hello** <img src=x onerror=alert(1)> <script>alert(1)</script>'
  }),
  request('2', { auxiliary: true, answer: 'internal title' }),
  request('3', { agent: 'task', answer: 'subagent answer' }),
  request('4', {
    answer: 'last reply',
    message_count: 5,
    tools: [{ id: 'a', name: 'read', preview: 'demo.md' }],
    attempts: 2
  })
]
const raw = JSON.stringify({
  model: 'alias',
  messages: [1, 2, 3, 4, { role: 'user', content: 'last input' }]
})
const changed = JSON.stringify({
  model: 'real',
  messages: [1, 2, 3, 4, { role: 'user', content: 'last input' }]
})
function detail(id: string): RequestDetail {
  const msg = {
    headers: { Authorization: ['Bearer [REDACTED #1]'] },
    size: 100,
    method: 'POST',
    body: raw,
    url: 'https://in.invalid/v1/messages'
  }
  const sent = {
    ...msg,
    url: 'https://up.invalid/v1/messages',
    headers: { Authorization: ['Bearer [REDACTED #2]'] },
    body: changed
  }
  return {
    summary: history.find((v) => v.id === id)!,
    packets: {
      received: msg,
      attempts: [
        {
          account_id: 10,
          first_byte_ms: 1,
          duration_ms: 3,
          sent: { ...sent, body: '', unchanged: true },
          returned: { status: 429, headers: {}, size: 0 }
        },
        {
          account_id: 11,
          first_byte_ms: 2,
          duration_ms: 8,
          sent,
          returned: { status: 200, headers: {}, size: 42, body: 'data: {"event":"hi"}' }
        }
      ]
    },
    replies: [
      { text: 'try again', tools: [], input: 0, cached: 0, output: 0, events: 0 },
      {
        text: 'last reply',
        thinking: 'public summary',
        tools: [
          {
            id: 'a',
            name: 'read',
            preview: 'demo.md',
            arguments: '{"path":"demo.md"}',
            result: 'file contents',
            result_id: '1'
          }
        ],
        input: 1,
        output: 2,
        cached: 0,
        events: 1
      }
    ]
  }
}
const global = () => ({
  plugins: [
    createI18n({
      legacy: false,
      locale: 'zh',
      messages: { zh: { admin: sessions, common: { loading: 'loading' } } }
    })
  ]
})
let wrapper: VueWrapper
async function render() {
  wrapper = mount(SessionBrowser, { global: global(), attachTo: document.body })
  await flushPromises()
}
async function click(label: string) {
  const button = wrapper.findAll('button').find((b) => b.text() === label)
  expect(button, label).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}
async function select() {
  await wrapper.get('.session-list .record').trigger('click')
  await flushPromises()
  await nextTick()
}
beforeEach(() => {
  vi.clearAllMocks()
  localStorage.clear()
  vi.mocked(sessionsAPI.list).mockResolvedValue(page)
  vi.mocked(sessionsAPI.traffic).mockResolvedValue({
    enabled: true,
    all_groups: true,
    retention_days: 7,
    dropped: 0,
    items: [],
    next: ''
  })
  vi.mocked(sessionsAPI.users).mockResolvedValue([{ id: 1, name: 'Person' }])
  vi.mocked(sessionsAPI.history).mockResolvedValue({ items: history, more: false })
  vi.mocked(sessionsAPI.detail).mockImplementation(async (id) => detail(id))
})
afterEach(() => {
  wrapper?.unmount()
  document.body.innerHTML = ''
  vi.useRealTimers()
})
describe('admin session inspector', () => {
  it('opens every model together and shows auxiliary, active and failed requests before selecting a session', async () => {
    const items = [
      request('1', {
        client: 'Codex',
        live: true,
        model: 'gpt-live',
        user: 'Alice',
        group_id: 7,
        key_id: 13
      }),
      request('2', {
        client: 'Claude Code',
        model: 'claude-alias',
        upstream_model: 'gpt-actual',
        account_id: 4,
        status: 200,
        group_id: 17,
        key_id: 14
      }),
      request('3', {
        client: 'API',
        auxiliary: true,
        model: 'gemini-lab',
        status: 503,
        failed: true,
        group_id: 99,
        key_id: 15
      })
    ]
    vi.mocked(sessionsAPI.traffic).mockResolvedValue({
      enabled: true,
      all_groups: true,
      retention_days: 7,
      dropped: 0,
      items,
      next: ''
    })
    wrapper = mount(SessionView, { global: global(), attachTo: document.body })
    await flushPromises()
    expect(wrapper.findAll('.traffic-row')).toHaveLength(3)
    expect(wrapper.text()).toContain('所有分组持续录制')
    expect(wrapper.text()).toContain('保留 7 天')
    for (const name of [
      'gpt-live',
      'claude-alias',
      'gpt-actual',
      'gemini-lab',
      '辅助请求',
      '503',
      '进行中'
    ])
      expect(wrapper.text()).toContain(name)
    expect(sessionsAPI.detail).not.toHaveBeenCalled()
    await wrapper.get('[data-traffic-id="2"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('.packet-details').text()).toContain('收到')
    expect(wrapper.findAll('[role=tab]')).toHaveLength(4)
    await wrapper.get('[aria-label="关闭"]').trigger('click')
    expect(wrapper.find('.packet-details').exists()).toBe(false)
  })

  it('keeps an earlier traffic page stable, resumes live updates and rejects stale results after filtering', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    const current = {
      enabled: true,
      all_groups: false,
      retention_days: 7,
      dropped: 0,
      items: [request('8', { model: 'stream-A', live: true })],
      next: 'cursor-a'
    }
    const earlier = { ...current, items: [request('3', { model: 'stream-B' })], next: '' }
    vi.mocked(sessionsAPI.traffic)
      .mockResolvedValue(current)
      .mockImplementationOnce(async () => current)
      .mockImplementationOnce(async () => earlier)
    wrapper = mount(SessionView, { global: global(), attachTo: document.body })
    await flushPromises()
    expect(wrapper.text()).toContain('stream-A')
    expect(wrapper.text()).toContain('部分分组持续录制')
    await click('更早')
    expect(wrapper.text()).toContain('stream-B')
    await vi.advanceTimersByTimeAsync(6200)
    expect(wrapper.text()).toContain('stream-B')
    await click('回到最新')
    expect(wrapper.text()).toContain('stream-A')
    await click('实时')
    vi.mocked(sessionsAPI.traffic).mockResolvedValue({
      ...current,
      items: [request('6', { model: 'updated' })]
    })
    await vi.advanceTimersByTimeAsync(6200)
    expect(wrapper.text()).not.toContain('updated')
    await click('已暂停')
    expect(wrapper.text()).toContain('updated')
    let resolve!: (v: typeof current) => void
    vi.mocked(sessionsAPI.traffic).mockImplementationOnce(
      () =>
        new Promise((done) => {
          resolve = done
        })
    )
    const input = wrapper.get('input[type=search]')
    await input.setValue('slow')
    await vi.advanceTimersByTimeAsync(350)
    vi.mocked(sessionsAPI.traffic).mockResolvedValue(earlier)
    await input.setValue('other')
    await vi.advanceTimersByTimeAsync(350)
    await flushPromises()
    resolve(current)
    await flushPromises()
    expect(wrapper.text()).toContain('stream-B')
    expect(wrapper.text()).not.toContain('stream-A')
    await click('会话记录')
    const calls = vi.mocked(sessionsAPI.traffic).mock.calls.length
    await vi.advanceTimersByTimeAsync(5000)
    expect(sessionsAPI.traffic).toHaveBeenCalledTimes(calls)
  })

  it('opens all requests by default and allows hiding auxiliary calls before navigating', async () => {
    await render()
    await click('加载更多')
    expect(vi.mocked(sessionsAPI.list).mock.lastCall?.[0].limit).toBe(400)
    await select()
    expect(wrapper.findAll('.pane')).toHaveLength(4)
    expect(wrapper.findAll('.request-list .record')).toHaveLength(4)
    expect(wrapper.get('.request-list .selected').text()).toContain('demo.md')
    await click('显示辅助请求')
    expect(wrapper.findAll('.request-list .record')).toHaveLength(3)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowUp' }))
    await flushPromises()
    expect(wrapper.get('.request-list .selected').text()).toContain('subagent answer')
    await wrapper.get('input[type=search]').trigger('keydown', { key: 'ArrowUp' })
    expect(wrapper.get('.request-list .selected').text()).toContain('subagent answer')
  })
  it('selects attempts, shows semantic differences, copies full raw bodies and opens a modal', async () => {
    await render()
    await select()
    const tabs = wrapper.findAll('[role=tab]')
    expect(tabs).toHaveLength(4)
    await tabs[1].trigger('click')
    expect(wrapper.get('.packet-details').text()).toContain('正文差异')
    expect(wrapper.get('.packet-details .line-through').text()).toContain('[REDACTED #1]')
    const copies = wrapper.findAll('button').filter((b) => b.text() === '复制 Raw')
    await copies[1].trigger('click')
    expect(copy).toHaveBeenCalledWith(changed)
    await click('复制 curl')
    expect(copy.mock.calls[1][0]).toContain('https://up.invalid/v1/messages')
    await wrapper.findAll('.packet-card')[1].get('.packet-heading + div').trigger('dblclick')
    expect(document.querySelector('[role=dialog]')?.textContent).toContain('文字换行')
    document.querySelector<HTMLButtonElement>('[aria-label="Close modal"]')?.click()
    await nextTick()
    const retry = wrapper.findAll('button').find((b) => b.text().includes('429'))
    await retry!.trigger('click')
    expect(wrapper.get('.packet-details').text()).toContain('发出与收到的正文相同')
    await tabs[2].trigger('click')
    expect(wrapper.get('.packet-details').text()).toContain('try again')
    await wrapper
      .findAll('button')
      .find((b) => b.text().includes('第 2 次'))!
      .trigger('click')
    expect(wrapper.get('.packet-details').text()).toContain('public summary')
    await tabs[3].trigger('click')
    expect(wrapper.get('.packet-details').text()).toContain('file contents')
    await wrapper
      .findAll('button')
      .find((b) => b.text().includes('跳转到请求'))!
      .trigger('click')
    await flushPromises()
    expect(vi.mocked(sessionsAPI.detail).mock.lastCall?.[0]).toBe('1')
    expect(wrapper.get('[aria-selected=true]').text()).toBe('收到')
  })
  it('follows chat interactions and strips active model HTML', async () => {
    await render()
    await click('对话')
    await select()
    expect(wrapper.findAll('.pane')).toHaveLength(2)
    expect(wrapper.get('.conversation strong').text()).toContain('Hello')
    expect(wrapper.find('.conversation img,.conversation script').exists()).toBe(false)
    await click('Test question')
    expect(wrapper.findAll('.pane')).toHaveLength(3)
    expect(wrapper.get('[aria-selected=true]').text()).toBe('收到')
    await wrapper.get('.conversation [role=button]').trigger('click')
    expect(wrapper.get('[aria-selected=true]').text()).toBe('返回')
    await wrapper.get('[aria-label="关闭"]').trigger('click')
    expect(wrapper.findAll('.pane')).toHaveLength(2)
  })
  it('preserves the conversation and suspends its keyboard shortcut on the usage tab', async () => {
    wrapper = mount(SessionView, { global: global(), attachTo: document.body })
    await flushPromises()
    await click('会话记录')
    await select()
    await click('模型用量')
    await vi.dynamicImportSettled()
    await flushPromises()
    expect(wrapper.get('header').text()).toContain('导出 CSV')
    expect(sessionsAPI.usage).toHaveBeenCalledTimes(1)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowUp' }))
    await flushPromises()
    expect(sessionsAPI.detail).toHaveBeenCalledTimes(1)
    await click('会话记录')
    expect(wrapper.get('.request-list .selected').text()).toContain('demo.md')
    expect(vi.mocked(sessionsAPI.detail).mock.lastCall?.[0]).toBe('4')
  })
  it('debounces search and pauses polling', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    await render()
    const input = wrapper.get('input[type=search]')
    await input.setValue('a')
    await input.setValue('ab')
    await vi.advanceTimersByTimeAsync(300)
    expect(sessionsAPI.list).toHaveBeenCalledTimes(2)
    expect(vi.mocked(sessionsAPI.list).mock.lastCall?.[0].q).toBe('ab')
    await click('实时')
    await vi.advanceTimersByTimeAsync(3500)
    expect(sessionsAPI.list).toHaveBeenCalledTimes(2)
    await click('已暂停')
    await vi.advanceTimersByTimeAsync(3100)
    expect(sessionsAPI.list).toHaveBeenCalledTimes(4)
  })
  it('never applies a slower result from a previous selection', async () => {
    await render()
    let resolve!: (data: { items: RequestRow[]; more: boolean }) => void
    vi.mocked(sessionsAPI.history).mockImplementationOnce(
      () =>
        new Promise((done) => {
          resolve = done
        })
    )
    const sessions = wrapper.findAll('.session-list .record')
    await sessions[0].trigger('click')
    await sessions[1].trigger('click')
    await flushPromises()
    resolve({ items: [request('7', { prompt: 'obsolete' })], more: false })
    await flushPromises()
    expect(wrapper.text()).not.toContain('obsolete')
    expect(wrapper.get('.request-list .selected').text()).toContain('demo.md')
  })
  it('keeps the selected request when loading the start of a partial turn', async () => {
    await render()
    vi.mocked(sessionsAPI.history).mockResolvedValueOnce({ items: history.slice(2), more: true })
    await select()
    expect(wrapper.get('.turns .selected').text()).toContain('第 1 问')
    expect(vi.mocked(sessionsAPI.detail).mock.lastCall?.[0]).toBe('4')
    vi.mocked(sessionsAPI.history).mockResolvedValueOnce({
      items: history.slice(0, 2),
      more: false
    })
    await click('加载更早的请求')
    expect(vi.mocked(sessionsAPI.history).mock.lastCall?.[2]).toBe('3')
    expect(wrapper.get('.turns .selected').text()).toContain('Test question')
    expect(wrapper.get('.request-list .selected').text()).toContain('demo.md')
    await click('显示辅助请求')
    expect(wrapper.get('.request-list .pane-title').text()).toContain('已隐藏 1 条辅助请求')
    expect(wrapper.get('.request-list .selected').text()).toContain('#2')
  })
  it.each([
    { request: { contents: [{ role: 'user', parts: [{ text: 'hello' }] }] } },
    { response: { input: [{ role: 'user', content: 'hello' }] } }
  ])('highlights new messages within provider envelopes', async (body) => {
    wrapper = mount(BodyTree, {
      props: { raw: JSON.stringify(body), added: 1, human: true },
      global: global()
    })
    expect(wrapper.get('details').classes()).toContain('border-amber-300')
    expect(wrapper.get('details').text()).toContain('hello')
  })
  it('defers old message rendering and highlights new and human entries', async () => {
    wrapper = mount(BodyTree, { props: { raw, added: 2, human: true }, global: global() })
    const items = wrapper.findAll('details')
    expect(items).toHaveLength(5)
    expect(items[0].find('pre').exists()).toBe(false)
    expect(items[3].classes()).toContain('border-emerald-300')
    expect(items[4].classes()).toContain('border-amber-300')
    ;(items[0].element as HTMLDetailsElement).open = true
    await items[0].trigger('toggle')
    expect(items[0].find('pre').exists()).toBe(true)
  })
})
