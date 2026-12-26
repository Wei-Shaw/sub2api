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

it.each([401, 429])('skips media and conflicting mappings and stops the batch on %i', async status => {
  const request = vi.fn().mockResolvedValueOnce(response(content + done)).mockResolvedValue(response(error(status)))
  vi.stubGlobal('fetch', request)
  const wrapper = mount(ModelProbePanel, { props: {
    accountId: 77, existing: ['existing'], candidates: ['gpt-image-2', 'alias', 'text', 'busy', 'later'],
    mappings: [{ from: 'alias', to: 'gpt-image-2' }]
  } })
  await wrapper.get('[data-testid=probe-models]').trigger('click')
  await flushPromises()
  expect(request.mock.calls.map(([url, init]) => [url, JSON.parse(init.body).model_id])).toEqual([
    ['/admin/accounts/77/test', 'text'], ['/admin/accounts/77/test', 'busy']
  ])
  expect(wrapper.emitted('change')).toBeUndefined()
  await wrapper.get('[data-testid=only-passed]').trigger('click')
  expect(wrapper.emitted('change')).toEqual([[['text']]])
})

it('selects only passing models even when the entire list already exists', async () => {
  const request = vi.fn().mockResolvedValueOnce(response(content + done)).mockResolvedValue(response(error(429)))
  vi.stubGlobal('fetch', request)
  const wrapper = mount(ModelProbePanel, { props: {
    accountId: 77, existing: ['good', 'busy', 'untested', 'gpt-image-2'], candidates: []
  } })
  const boxes = wrapper.findAll<HTMLInputElement>('input[type=checkbox]')
  expect(boxes.every(box => box.element.checked && !box.element.disabled)).toBe(true)
  const onlyPassed = wrapper.get('[data-testid=only-passed]')
  expect(onlyPassed.attributes('disabled')).toBeDefined()
  await wrapper.get('[data-testid=probe-models]').trigger('click')
  await flushPromises()
  expect(boxes.every(box => box.element.checked)).toBe(true)
  await onlyPassed.trigger('click')
  expect(wrapper.emitted('change')).toEqual([[['good']]])
  await wrapper.setProps({ existing: ['good'] })
  expect(boxes.map(box => box.element.checked)).toEqual([true, false, false, false])
  await boxes[1].setValue(true)
  expect(wrapper.emitted('toggle')).toEqual([['busy']])
  expect(wrapper.text()).toContain('admin.accounts.probe.limited')
})

it('keeps failed entries selected when no tests pass, and lets the user clear manually', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response(error(403))))
  const wrapper = mount(ModelProbePanel, { props: { accountId: 1, existing: ['only'], candidates: [] } })
  await wrapper.get('[data-testid=probe-models]').trigger('click')
  await flushPromises()
  expect(wrapper.get('[data-testid=only-passed]').attributes('disabled')).toBeDefined()
  expect(wrapper.emitted('change')).toBeUndefined()
  await wrapper.findAll('button').find(b => b.text().includes('clear'))!.trigger('click')
  expect(wrapper.emitted('change')).toEqual([[[]]])
  await wrapper.setProps({ existing: [] })
  expect(wrapper.text()).toContain('supportsAllModels')
  expect(wrapper.get<HTMLInputElement>('input[type=checkbox]').element.checked).toBe(false)
})

it('aborts stale requests when candidates change and ignores late results', async () => {
  let finish!: () => void
  const request = vi.fn(() => new Promise(resolve => { finish = () => resolve(response(content + done)) }))
  vi.stubGlobal('fetch', request)
  const wrapper = mount(ModelProbePanel, { props: { accountId: 1, existing: [], candidates: ['old', 'later'] } })
  await wrapper.get('[data-testid=probe-models]').trigger('click')
  await wrapper.setProps({ candidates: ['new'] })
  finish()
  await flushPromises()
  expect(request).toHaveBeenCalledTimes(1)
  expect(wrapper.text()).toContain('admin.accounts.probe.passed 0')
  expect(wrapper.get('[data-testid=only-passed]').attributes('disabled')).toBeDefined()
})
