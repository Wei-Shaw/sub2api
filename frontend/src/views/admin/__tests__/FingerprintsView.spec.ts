import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import fingerprints from '@/i18n/locales/en/admin/fingerprints'
import FingerprintsView from '../FingerprintsView.vue'

const { get, post } = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { get, post } }))
vi.mock('vue-router', () => ({ useRoute: () => ({ query: {} }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<div><slot /></div>' } }))

const baseline = { Model: 'gpt-6.3-astra', Effort: 'medium', Version: 3, Suite: 'numeric-328-v1', Count: 12 }

async function renderView() {
  const i18n = createI18n({ legacy: false, locale: 'en', messages: { en: { admin: { fingerprints } } } })
  const wrapper = mount(FingerprintsView, { global: { plugins: [i18n] } })
  await flushPromises()
  return wrapper
}

describe('Fingerprint profiles', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    get.mockResolvedValue({
      data: {
        Prompt: 'fixture',
        Suite: baseline.Suite,
        Profiles: [baseline, { ...baseline, Effort: 'high', Version: 5 }],
        Accounts: [{ ID: 42, Name: 'Fixture', Schedulable: true, Wait: 0, Running: false }],
        History: [],
        Plans: []
      }
    })
    post.mockResolvedValue({ data: true })
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('switches cooldowns and allows a second account while another check is running', async () => {
    const snapshot = {
      Prompt: 'fixture', Suite: baseline.Suite, Profiles: [baseline], History: [], Plans: [],
      Accounts: [
        { ID: 42, Name: 'A', Schedulable: true, Wait: 900, Running: false },
        { ID: 43, Name: 'B', Schedulable: true, Wait: 0, Running: false },
        { ID: 44, Name: 'C', Schedulable: true, Wait: 0, Running: false }
      ]
    }
    get.mockResolvedValue({ data: snapshot })
    let finish!: () => void
    post.mockImplementationOnce(() => new Promise((resolve) => {
      finish = () => resolve({ data: { Result: { Account: 43, State: 'limited', Sample: {} } } })
    }))
    const wrapper = await renderView()
    try {
      await wrapper.findAll('nav button')[1].trigger('click')
      const form = wrapper.findAll('section').find((item) => item.text().includes(fingerprints.manualCheck))!
      const select = form.findAll('select')[1]
      const button = form.get('button.btn-primary')
      expect(form.text()).toContain('Account cooldown · 900s')
      expect(button.attributes('disabled')).toBeDefined()
      await select.setValue('43')
      expect(form.text()).not.toContain('Account cooldown')
      expect(button.attributes('disabled')).toBeUndefined()
      await button.trigger('click')
      expect(post).toHaveBeenCalledWith('/admin/fingerprints/probe', expect.objectContaining({ Account: 43 }), expect.anything())
      expect(button.attributes('disabled')).toBeDefined()
      expect((select.element as HTMLSelectElement).matches(':disabled')).toBe(false)
      await select.setValue('44')
      expect(button.attributes('disabled')).toBeUndefined()
      finish()
      await flushPromises()
      expect(button.attributes('disabled')).toBeUndefined()
      await select.setValue('42')
      expect(button.attributes('disabled')).toBeDefined()
    } finally {
      wrapper.unmount()
    }
  })

  it('binds a schedule to its own baseline and keeps auto-pause opt-in', async () => {
    const wrapper = await renderView()
    try {
      await wrapper.findAll('nav button')[2].trigger('click')
      const form = wrapper.get('section.layout')
      const selects = form.findAll('select')
      await selects[1].setValue(baseline.Model + '|high')
      await selects[2].setValue('4')
      await form.get('button.btn-primary').trigger('click')
      await flushPromises()
      expect(post).toHaveBeenCalledTimes(1)
      expect(post).toHaveBeenCalledWith(
        '/admin/fingerprints/schedule',
        expect.objectContaining({
          Action: 'save',
          Account: 42,
          Model: baseline.Model,
          Effort: 'high',
          Version: 5,
          Attempts: 4,
          Threshold: 0
        })
      )
    } finally {
      wrapper.unmount()
    }
  })

  it('submits atypical output for the shared parser after confirmation', async () => {
    const wrapper = await renderView()
    try {
      const input = 'Here: 1 2 356'
      get.mockResolvedValueOnce({ data: { ...baseline, Samples: [] } })
      post.mockResolvedValueOnce({ data: { ...baseline, Version: 4, Samples: [{ Numbers: [1, 2, 356], Extra: true, Source: 0 }] } })
      await wrapper.get('textarea').setValue(input)
      const button = wrapper.findAll('button').find((b) => b.text() === fingerprints.save)
      await button!.trigger('click')
      await flushPromises()
      expect(window.confirm).toHaveBeenCalledOnce()
      expect(post).toHaveBeenCalledWith('/admin/fingerprints/profile', expect.objectContaining({
        Samples: [{ Numbers: [], Input: input, Source: 0 }]
      }))
      expect(wrapper.text()).toContain('3 / 328 integers · 1 out of range')
      expect(wrapper.text()).toContain('Other content')
    } finally {
      wrapper.unmount()
    }
  })

  it('rejects oversized input before confirmation or upload', async () => {
    const wrapper = await renderView()
    try {
      await wrapper.get('textarea').setValue('1'.repeat(16385))
      const button = wrapper.findAll('button').find((b) => b.text() === fingerprints.save)
      expect(button).toBeDefined()
      await button!.trigger('click')
      expect(wrapper.get('[role=alert]').text()).toContain('16 KiB')
      expect(window.confirm).not.toHaveBeenCalled()
      expect(post).not.toHaveBeenCalled()
    } finally {
      wrapper.unmount()
    }
  })
})
