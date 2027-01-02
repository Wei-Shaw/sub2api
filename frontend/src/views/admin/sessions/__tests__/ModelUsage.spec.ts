import { beforeEach, afterEach, it, expect, vi } from 'vitest'
import { mount, flushPromises, type VueWrapper } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { createPinia } from 'pinia'
import sessions from '@/i18n/locales/zh/admin/sessions'
import ModelUsage from '../ModelUsage.vue'
import { sessionsAPI, type UsageRow } from '@/api/admin/sessions'

vi.mock('@/api/admin/sessions', () => ({
  sessionsAPI: { usage: vi.fn(), prices: vi.fn(), savePrices: vi.fn() }
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn() }) }))
const sample: UsageRow = {
  previous: false,
  user_id: 1,
  user: 'Alice',
  group_id: 11,
  group: 'Example',
  key_id: 7,
  key_name: 'test',
  coding: true,
  platform: 'provider',
  model: 'sample-high',
  requests: 5,
  input: 1000000,
  cached: 0,
  output: 0,
  failures: 1,
  duration_ms: 10000,
  last_used: '2026-01-01T01:00:00Z'
}
const catalog = { 'sample-high': { prefix: 'sample-high', input: 2, cached: 0, output: 0 } }
let wrapper: VueWrapper

beforeEach(async () => {
  vi.clearAllMocks()
  vi.mocked(sessionsAPI.usage).mockResolvedValue({
    items: [
      sample,
      { ...sample, user_id: 2, user: 'Bob', coding: false },
      { ...sample, previous: true }
    ],
    pending: 0,
    catalog
  })
  vi.mocked(sessionsAPI.prices).mockResolvedValue([])
  vi.mocked(sessionsAPI.savePrices).mockImplementation(async (p) => p)
  wrapper = mount(ModelUsage, {
    attachTo: document.body,
    global: {
      plugins: [
        createPinia(),
        createI18n({
          locale: 'zh',
          legacy: false,
          messages: { zh: { admin: sessions, common: { loading: 'loading' } } }
        })
      ]
    }
  })
  await flushPromises()
})
afterEach(() => {
  wrapper.unmount()
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
})

async function click(text: string) {
  const b = wrapper.findAll('button').find((x) => x.text() === text)
  expect(b, text).toBeDefined()
  await b!.trigger('click')
  await flushPromises()
}

it('filters by purpose, expands rows, merges families and changes the metric', async () => {
  expect(wrapper.text()).toContain('Alice')
  expect(wrapper.text()).toContain('Bob')
  expect(wrapper.get('thead').text()).not.toContain('sample-high')
  expect(wrapper.get('thead').text()).toContain('模型数')
  expect(wrapper.get('thead').text()).toContain('主力模型')
  await click('写代码')
  expect(wrapper.text()).not.toContain('Bob')
  await click('Alice')
  expect(wrapper.get('tr.nested').text()).toContain('Example')
  await click('按项目')
  await click('Example')
  expect(wrapper.get('tr.nested').text()).toContain('Alice')
  await click('折算花费')
  expect(wrapper.get('tfoot').text()).toContain('¥2.00')
  await click('按模型')
  await click('sample')
  expect(wrapper.get('thead').text()).toContain('厂商')
  expect(wrapper.get('tr.nested').text()).toContain('Alice')
  expect(wrapper.get('tr.nested').text()).toContain('20.0%')
  expect(wrapper.get('tr.nested').findAll('td')).toHaveLength(15)
  await wrapper.get('input[type=checkbox]').setValue(false)
  expect(wrapper.get('tbody').text()).toContain('sample-high')
})
it('edits estimate-only rates and reprices the current selection', async () => {
  await click('折算花费')
  await click('折算单价')
  const inputs = [
    ...document.querySelectorAll<HTMLInputElement>('[role=dialog] input[type=number]')
  ]
  expect(inputs).toHaveLength(3)
  inputs.forEach((i, n) => {
    i.value = String(n === 0 ? 5 : 0)
    i.dispatchEvent(new Event('input'))
  })
  const save = [...document.querySelectorAll<HTMLButtonElement>('[role=dialog] button')].find(
    (b) => b.textContent?.trim() === '保存'
  )
  save!.click()
  await flushPromises()
  expect(sessionsAPI.savePrices).toHaveBeenCalledWith([
    { prefix: 'sample-high', input: 5, cached: 0, output: 0 }
  ])
  expect(wrapper.get('tfoot').text()).toContain('¥10.00')
})
it('exports only the current filtered rows and never the previous period', async () => {
  const blobs: Blob[] = []
  const create = vi.fn((blob: Blob) => {
    blobs.push(blob)
    return 'blob:test'
  })
  vi.stubGlobal('URL', { createObjectURL: create, revokeObjectURL: vi.fn() })
  const anchor = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  await wrapper.get('input[type=search]').setValue('Alice')
  await click('导出 CSV')
  expect(anchor).toHaveBeenCalledOnce()
  anchor.mockRestore()
  const text = await new Promise<string>((resolve) => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result))
    reader.readAsText(blobs[0])
  })
  expect(text.split('Alice')).toHaveLength(2)
  expect(text).not.toContain('Bob')
  expect(text).toContain('来源类型')
  expect(text).toContain('失败次数')
})
it('rejects overlong custom ranges before starting another query', async () => {
  await click('自定义')
  const inputs = wrapper.findAll('input[type=date]')
  await inputs[0].setValue('2022-01-01')
  expect(wrapper.get('[role=alert]').text()).toContain('92')
})

it('expands a model family into variants and users with per-parent shares', async () => {
  vi.mocked(sessionsAPI.usage).mockResolvedValueOnce({
    items: [sample, { ...sample, model: 'sample-low', requests: 15, user_id: 2, user: 'Bob' }],
    pending: 0,
    catalog
  })
  await click('今天')
  await click('请求次数')
  await click('按模型')
  await wrapper.get('tbody tr').trigger('click')
  const details = wrapper.findAll('tr.nested')
  expect(details).toHaveLength(4)
  expect(details[0].text()).toContain('sample-low')
  expect(details[0].text()).toContain('75.0%')
  expect(details[1].text()).toContain('sample-high')
  expect(details[2].text()).toContain('Bob')
  expect(details[3].text()).toContain('Alice')
  await wrapper.get('tbody tr').trigger('click')
  expect(wrapper.find('tr.nested').exists()).toBe(false)
})
