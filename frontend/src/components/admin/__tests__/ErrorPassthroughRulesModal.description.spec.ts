import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ErrorPassthroughRulesModal from '../ErrorPassthroughRulesModal.vue'

const mocks = vi.hoisted(() => ({
  list: vi.fn(), create: vi.fn(), update: vi.fn(), showError: vi.fn(), showSuccess: vi.fn()
}))
vi.mock('@/api/admin', () => ({
  adminAPI: { errorPassthrough: { list: mocks.list, create: mocks.create, update: mocks.update } }
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: mocks.showError, showSuccess: mocks.showSuccess })
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)
beforeEach(() => vi.resetAllMocks())

const rule = {
  id: 7, name: 'Rule', enabled: true, priority: 1, error_codes: [429], keywords: [],
  platforms: [], match_mode: 'any', passthrough_code: true, response_code: null,
  passthrough_body: true, custom_message: null, skip_monitoring: false, description: 'Old description'
}

async function openRules() {
  mocks.list.mockResolvedValue([rule])
  const wrapper = mount(ErrorPassthroughRulesModal, {
    props: { show: false },
    global: { stubs: {
      BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /></div>' },
      ConfirmDialog: true, Icon: true
    } }
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

const descriptionInput = 'input[placeholder="admin.errorPassthrough.form.descriptionPlaceholder"]'

describe('error passthrough rule description', () => {
  it('sends an empty description when the existing one is cleared on edit', async () => {
    const wrapper = await openRules()
    await wrapper.get('button[title="common.edit"]').trigger('click')
    const input = wrapper.get(descriptionInput)
    expect((input.element as HTMLInputElement).value).toBe('Old description')
    await input.setValue('  ')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(mocks.showError).not.toHaveBeenCalled()
    expect(mocks.update).toHaveBeenCalledOnce()
    expect(mocks.update.mock.calls[0][0]).toBe(7)
    expect(mocks.update.mock.calls[0][1]).toHaveProperty('description', '')
  })

  it('still sends null for a blank description on create', async () => {
    const wrapper = await openRules()
    await wrapper.findAll('button').find(b => b.text() === 'admin.errorPassthrough.createRule')!.trigger('click')
    await wrapper.get('input[placeholder="admin.errorPassthrough.form.namePlaceholder"]').setValue('New rule')
    await wrapper.get('[placeholder="admin.errorPassthrough.form.errorCodesPlaceholder"]').setValue('500')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(mocks.showError).not.toHaveBeenCalled()
    expect(mocks.create).toHaveBeenCalledOnce()
    expect(mocks.create.mock.calls[0][0]).toHaveProperty('description', null)
  })
})
