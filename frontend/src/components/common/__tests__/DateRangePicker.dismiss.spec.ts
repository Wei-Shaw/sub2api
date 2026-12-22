import { mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick, ref } from 'vue'
import DateRangePicker from '../DateRangePicker.vue'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key, locale: ref('en') }) }))
let wrapper: ReturnType<typeof mount<typeof DateRangePicker>>
beforeEach(() => { vi.useFakeTimers(); vi.setSystemTime(new Date(2026, 8, 13, 12)) })
afterEach(() => { wrapper?.unmount(); vi.useRealTimers() })

async function chooseDraft() {
  wrapper = mount(DateRangePicker, {
    props: {
      startDate: '2026-09-13', endDate: '2026-09-13',
      'onUpdate:startDate': (startDate: string) => { void wrapper.setProps({ startDate }) },
      'onUpdate:endDate': (endDate: string) => { void wrapper.setProps({ endDate }) },
    },
  })
  await wrapper.get('.date-picker-trigger').trigger('click')
  await wrapper.findAll('.date-picker-preset').find(node => node.text() === 'dates.last7Days')!.trigger('click')
}

describe('controlled usage dates', () => {
  const calendar = { startDate: '2026-09-12', endDate: '2026-09-13' }
  const asOf = new Date(2026, 8, 13, 11, 52).toISOString()
  const trigger = () => wrapper.get('.date-picker-trigger')
  const rolling = () => wrapper.findAll('.date-picker-preset').find(node => node.text() === 'dates.last24Hours')!

  it('does not infer a rolling window from an explicitly bound calendar range', async () => {
    wrapper = mount(DateRangePicker, { props: { ...calendar, asOf: undefined } })
    expect(trigger().text()).not.toContain('dates.last24Hours')
    await trigger().trigger('click')
    await rolling().trigger('click')
    document.body.click()
    await nextTick()
    expect(trigger().text()).not.toContain('dates.last24Hours')
    await trigger().trigger('click')
    expect(rolling().attributes('aria-pressed')).toBe('false')
    await wrapper.get('.date-picker-apply').trigger('click')
    expect(wrapper.emitted('change')).toEqual([[{ ...calendar, preset: null }]])
  })

  it.each(['outside', 'escape', 'toggle'])('restores the pinned cutoff after %s and clears it on manual re-selection', async (method) => {
    wrapper = mount(DateRangePicker, { props: { ...calendar, asOf } })
    await trigger().trigger('click')
    await wrapper.get('input[type="date"]').setValue('2026-09-04')
    if (method === 'outside') document.body.click()
    else if (method === 'escape') document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    else await trigger().trigger('click')
    await nextTick()
    expect(trigger().text()).toContain('11:52')
    expect(wrapper.emitted('change')).toBeUndefined()
    await trigger().trigger('click')
    expect(rolling().attributes('aria-pressed')).toBe('true')
    const input = wrapper.get<HTMLInputElement>('input[type="date"]')
    expect(input.element.value).toBe(calendar.startDate)
    await input.trigger('click')
    expect(rolling().attributes('aria-pressed')).toBe('false')
    await wrapper.get('.date-picker-apply').trigger('click')
    expect(wrapper.emitted('change')).toEqual([[{ ...calendar, preset: null }]])
    await wrapper.setProps({ asOf: undefined })
    expect(trigger().text()).not.toContain('dates.last24Hours')
    await trigger().trigger('click')
    expect(rolling().attributes('aria-pressed')).toBe('false')
  })
})

describe('DateRangePicker unapplied changes', () => {
  it.each(['outside', 'escape', 'toggle'])('discards draft dates when dismissed with %s', async (method) => {
    await chooseDraft()
    if (method === 'outside') document.body.click()
    else if (method === 'escape') document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    else await wrapper.get('.date-picker-trigger').trigger('click')
    await nextTick()
    expect(wrapper.emitted('change')).toBeUndefined()
    expect(wrapper.get('.date-picker-trigger').text()).toContain('dates.today')
    await wrapper.get('.date-picker-trigger').trigger('click')
    expect(wrapper.findAll<HTMLInputElement>('input[type="date"]').map(input => input.element.value))
      .toEqual(['2026-09-13', '2026-09-13'])
  })

  it('retains a newly applied range after the parent accepts both updates', async () => {
    await chooseDraft()
    await wrapper.get('.date-picker-apply').trigger('click')
    await nextTick()
    expect(wrapper.emitted('change')).toEqual([[{ startDate: '2026-09-07', endDate: '2026-09-13', preset: '7days' }]])
    expect(wrapper.get('.date-picker-trigger').text()).toContain('dates.last7Days')
    await wrapper.get('.date-picker-trigger').trigger('click')
    expect(wrapper.findAll<HTMLInputElement>('input[type="date"]').map(input => input.element.value))
      .toEqual(['2026-09-07', '2026-09-13'])
  })
})
