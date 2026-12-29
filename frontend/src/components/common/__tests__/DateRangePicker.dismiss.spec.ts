import { mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick, ref } from 'vue'
import DateRangePicker from '../DateRangePicker.vue'

vi.mock('vue-i18n', async (original) => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string, params?: { time: string }) => params?.time ?? key, locale: ref('en') }) }))
let wrapper: ReturnType<typeof mount<typeof DateRangePicker>>
beforeEach(() => { vi.useFakeTimers(); vi.setSystemTime(new Date(2026, 8, 13, 12)) })
afterEach(() => { wrapper?.unmount(); vi.useRealTimers() })

async function chooseDraft() {
  wrapper = mount(DateRangePicker, {
    props: {
      startDate: '2026-09-13', endDate: '2026-09-13',
      onChange: (value) => { if ('startDate' in value) void wrapper.setProps(value) },
    },
  })
  await wrapper.get('.date-picker-trigger').trigger('click')
  await wrapper.get('input[type="date"]').setValue('2026-09-07')
}

describe('DateRangePicker unapplied changes', () => {
  describe.each(['rolling', 'calendar'])('%s selection', (mode) => {
    it.each(['outside', 'escape', 'toggle', 'cancel'])('discards the draft on %s', async (method) => {
      const asOf = mode === 'rolling' ? new Date(2026, 8, 13, 11, 52).toISOString() : undefined
      const calendar = { startDate: asOf ? '2026-09-12' : '2026-09-13', endDate: '2026-09-13' }
      wrapper = mount(DateRangePicker, { props: { ...calendar, asOf } })
      const trigger = wrapper.get('.date-picker-trigger')
      await trigger.trigger('click')
      await wrapper.get('input[type="date"]').setValue('2026-09-04')
      if (method === 'outside') document.body.click()
      else if (method === 'escape') document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
      else if (method === 'cancel') await wrapper.get('.date-picker-cancel').trigger('click')
      else await trigger.trigger('click')
      await nextTick()
      expect(wrapper.emitted('change')).toBeUndefined()
      expect(trigger.text()).toContain(asOf ? '11:52' : 'dates.today')
      await trigger.trigger('click')
      expect(wrapper.findAll<HTMLInputElement>('input').map(input => input.element.value)).toEqual(Object.values(calendar))
      if (asOf) {
        expect(wrapper.get('[aria-pressed="true"]').text()).toBe('dates.last24Hours')
        expect(wrapper.get('.date-picker-summary').text().match(/11:52/g)).toHaveLength(2)
        await wrapper.get('.date-picker-apply').trigger('click')
        expect(wrapper.emitted('change')).toEqual([[calendar]])
        await wrapper.setProps({ asOf: undefined })
        expect(trigger.text()).not.toContain('dates.last24Hours')
      }
    })
  })

  it('rejects incomplete, reversed, and out-of-range dates on click and Enter', async () => {
    await chooseDraft()
    const [start, end] = wrapper.findAll('input')
    for (const [value, message] of [['', 'incomplete'], ['2026-09-02', 'reversed'], ['2026-09-15', 'tooLate']]) {
      await end.setValue(value)
      expect(wrapper.get('[role=status]').text()).toBe('dates.' + message)
      expect(wrapper.get('.date-picker-apply').attributes('disabled')).toBeDefined()
      await end.trigger('keydown', { key: 'Enter' })
      expect(wrapper.emitted('change')).toBeUndefined()
    }
    await end.setValue('2026-09-10')
    await start.trigger('keydown', { key: 'Enter' })
    expect(wrapper.emitted('change')).toEqual([[{ startDate: '2026-09-07', endDate: '2026-09-10' }]])
  })

  it('retains a newly applied range after the parent accepts the change', async () => {
    await chooseDraft()
    await wrapper.get('.date-picker-apply').trigger('click')
    await nextTick()
    expect(wrapper.emitted('change')).toEqual([[{ startDate: '2026-09-07', endDate: '2026-09-13' }]])
    expect(wrapper.get('.date-picker-trigger').text()).toContain('dates.last7Days')
    await wrapper.get('.date-picker-trigger').trigger('click')
    expect(wrapper.findAll<HTMLInputElement>('input[type="date"]').map(input => input.element.value))
      .toEqual(['2026-09-07', '2026-09-13'])
  })
})
