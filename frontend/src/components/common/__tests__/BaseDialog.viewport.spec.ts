import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import BaseDialog from '../BaseDialog.vue'

enableAutoUnmount(afterEach)
afterEach(() => { vi.unstubAllGlobals() })

describe('BaseDialog visual viewport', () => {
  it('follows keyboard resize and viewport panning only while open', async () => {
    const viewport = Object.assign(new EventTarget(), {
      width: 393, height: 650, offsetTop: 0, offsetLeft: 0
    })
    const remove = vi.spyOn(viewport, 'removeEventListener')
    vi.stubGlobal('visualViewport', viewport)
    const wrapper = mount(BaseDialog, {
      props: { show: false, title: 'Edit user', zIndex: 70 },
      global: { stubs: { teleport: true, transition: false } }
    })
    await wrapper.setProps({ show: true })
    const overlay = wrapper.get('.modal-overlay').element as HTMLElement
    expect(overlay.style.getPropertyValue('--dialog-viewport-height')).toBe('650px')
    expect(overlay.style.zIndex).toBe('70')
    viewport.height = 320
    viewport.dispatchEvent(new Event('resize'))
    await nextTick()
    expect(overlay.style.getPropertyValue('--dialog-viewport-height')).toBe('320px')
    viewport.offsetTop = 80
    viewport.offsetLeft = 12
    viewport.dispatchEvent(new Event('scroll'))
    await nextTick()
    expect(overlay.style.getPropertyValue('--dialog-viewport-top')).toBe('80px')
    expect(overlay.style.getPropertyValue('--dialog-viewport-left')).toBe('12px')
    await wrapper.setProps({ show: false })
    expect(remove).toHaveBeenCalledWith('resize', expect.any(Function))
    expect(remove).toHaveBeenCalledWith('scroll', expect.any(Function))
    viewport.height = 650
    viewport.offsetTop = 0
    await wrapper.setProps({ show: true })
    expect((wrapper.get('.modal-overlay').element as HTMLElement).style.getPropertyValue('--dialog-viewport-height')).toBe('650px')
    remove.mockClear()
    wrapper.unmount()
    expect(remove).toHaveBeenCalledTimes(2)
  })

  it('uses CSS viewport sizing when VisualViewport is unavailable', () => {
    vi.stubGlobal('visualViewport', undefined)
    const wrapper = mount(BaseDialog, {
      props: { show: true, title: 'Edit user' },
      global: { stubs: { teleport: true } }
    })
    expect((wrapper.get('.modal-overlay').element as HTMLElement).style.getPropertyValue('--dialog-viewport-height')).toBe('')
  })
})
