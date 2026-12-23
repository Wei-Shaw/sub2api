import { mount, flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import ModelProbePanel from '../ModelProbePanel.vue'
import { readProbe } from '../modelProbe'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/api/client', () => ({ buildApiUrl: (path: string) => path }))
beforeEach(() => { vi.stubGlobal('localStorage', { getItem: () => 'test' }) })
afterEach(() => { vi.unstubAllGlobals() })

const content = 'data: {"type":"content","text":"hello"}\n'
const done = 'data: {"type":"test_complete","success":true}\n'
const error = (status: number) => 'data: {"type":"error","error":"API returned ' + status + ': failed"}'
const response = (body: string) => ({ ok: true, text: async () => body })

it('requires both nonempty output and completion and distinguishes failures', () => {
  expect(readProbe(content)).toBe('failed')
  expect(readProbe(done)).toBe('failed')
  expect(readProbe(content + done)).toBe('passed')
  expect(readProbe(content + error(401))).toBe('auth')
  expect(readProbe(error(403))).toBe('denied')
  expect(readProbe(error(400))).toBe('failed')
  expect(readProbe(error(400).replace('failed', 'model_not_found'))).toBe('unsupported')
})

it('skips media and conflicting mappings, stops at 429 and only proposes new successes', async () => {
  const request = vi.fn().mockResolvedValueOnce(response(content + done)).mockResolvedValue(response(error(429)))
  vi.stubGlobal('fetch', request)
  const wrapper = mount(ModelProbePanel, { props: {
    accountId: 77, existing: ['existing'], candidates: ['gpt-image-2', 'alias', 'text', 'busy', 'later'],
    mappings: [{ from: 'alias', to: 'gpt-image-2' }]
  } })
  await wrapper.get('button.btn-secondary').trigger('click')
  await flushPromises()
  expect(request.mock.calls.map(([url, init]) => [url, JSON.parse(init.body).model_id])).toEqual([
    ['/admin/accounts/77/test', 'text'], ['/admin/accounts/77/test', 'busy']
  ])
  expect(wrapper.emitted('apply')).toBeUndefined()
  await wrapper.get('button.btn-primary').trigger('click')
  expect(wrapper.emitted('apply')).toEqual([[['text']]])
})

it('aborts stale requests when candidates change and ignores late results', async () => {
  let finish!: () => void
  const request = vi.fn(() => new Promise(resolve => { finish = () => resolve(response(content + done)) }))
  vi.stubGlobal('fetch', request)
  const wrapper = mount(ModelProbePanel, { props: { accountId: 1, existing: [], candidates: ['old', 'later'] } })
  await wrapper.get('button.btn-secondary').trigger('click')
  await wrapper.setProps({ candidates: ['new'] })
  finish()
  await flushPromises()
  expect(request).toHaveBeenCalledTimes(1)
  expect(wrapper.text()).not.toContain('passed')
  expect(wrapper.get('button.btn-primary').attributes('disabled')).toBeDefined()
})
