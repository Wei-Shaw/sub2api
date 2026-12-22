import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import TLSFingerprintProfilesModal from '../TLSFingerprintProfilesModal.vue'

const mocks = vi.hoisted(() => ({
  list: vi.fn(), create: vi.fn(), update: vi.fn(), showError: vi.fn(), showSuccess: vi.fn()
}))
vi.mock('@/api/admin', () => ({
  adminAPI: { tlsFingerprintProfiles: { list: mocks.list, create: mocks.create, update: mocks.update } }
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: mocks.showError, showSuccess: mocks.showSuccess })
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)
beforeEach(() => vi.resetAllMocks())

const profile = {
  id: 9, name: 'Chrome', description: 'Old description', enable_grease: true,
  cipher_suites: [4865], curves: [29], point_formats: [0], signature_algorithms: [1027],
  alpn_protocols: ['h2'], supported_versions: [772], key_share_groups: [29], psk_modes: [1],
  extensions: [0], created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z'
}

async function openProfiles() {
  mocks.list.mockResolvedValue([profile])
  const wrapper = mount(TLSFingerprintProfilesModal, {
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

const descriptionInput = 'input[placeholder="admin.tlsFingerprintProfiles.form.descriptionPlaceholder"]'

describe('TLS fingerprint profile description', () => {
  it('sends an empty description when the existing one is cleared on edit', async () => {
    const wrapper = await openProfiles()
    await wrapper.get('button[title="common.edit"]').trigger('click')
    const input = wrapper.get(descriptionInput)
    expect((input.element as HTMLInputElement).value).toBe('Old description')
    await input.setValue('')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(mocks.showError).not.toHaveBeenCalled()
    expect(mocks.update).toHaveBeenCalledOnce()
    expect(mocks.update.mock.calls[0][0]).toBe(9)
    expect(mocks.update.mock.calls[0][1]).toHaveProperty('description', '')
  })

  it('still sends null for a blank description on create', async () => {
    const wrapper = await openProfiles()
    await wrapper.findAll('button').find(b => b.text() === 'admin.tlsFingerprintProfiles.createProfile')!.trigger('click')
    await wrapper.get('input[placeholder="admin.tlsFingerprintProfiles.form.namePlaceholder"]').setValue('Firefox')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(mocks.showError).not.toHaveBeenCalled()
    expect(mocks.create).toHaveBeenCalledOnce()
    expect(mocks.create.mock.calls[0][0]).toHaveProperty('description', null)
  })
})
