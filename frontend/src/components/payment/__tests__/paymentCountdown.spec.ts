import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import PaymentQRDialog from '../PaymentQRDialog.vue'
import PaymentStatusPanel from '../PaymentStatusPanel.vue'
import PaymentQRCodeView from '@/views/user/PaymentQRCodeView.vue'

vi.mock('vue-i18n', async (importOriginal) => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('@/components/layout/AppLayout.vue', () => ({
  default: { template: '<div><slot /></div>' },
}))
const getOrder = vi.hoisted(() => vi.fn())
const push = vi.hoisted(() => vi.fn())
vi.mock('@/stores', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@/api/payment', () => ({ paymentAPI: { getOrder } }))
vi.mock('qrcode', () => ({ default: { toCanvas: vi.fn() } }))
vi.mock('vue-router', () => ({
  useRoute: () => ({ query: { order_id: '42', qr: qrCode, expires_at: expiresAt } }),
  useRouter: () => ({ push }),
}))

const start = Date.parse('2026-09-30T12:00:00Z')
let skew: number
let expiresAt: string
let qrCode: string
function response(status: string) {
  return { data: {
    id: 42, amount: 20, pay_amount: 20, status,
    server_time: new Date(Date.now() - skew).toISOString(),
    expires_at: expiresAt,
  } }
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.useFakeTimers()
  skew = 0
  qrCode = 'qr-data'
  expiresAt = new Date(start + 120_000).toISOString()
  vi.setSystemTime(start)
  getOrder.mockReset().mockImplementation(async () => response('PENDING'))
  push.mockReset()
})
afterEach(() => vi.useRealTimers())

async function open(kind: 'dialog' | 'panel' | 'page') {
  const props = { orderId: 42, qrCode, expiresAt, paymentType: 'custom' }
  const global = { plugins: [createPinia()], stubs: {
    Icon: true,
    AppLayout: { template: '<div><slot /></div>' },
    BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
  } }
  const wrapper = kind === 'page' ? mount(PaymentQRCodeView, { global })
    : kind === 'panel' ? mount(PaymentStatusPanel, { props, global })
      : mount(PaymentQRDialog, { props: { ...props, show: false }, global })
  if (kind === 'dialog') await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

describe.each(['dialog', 'panel', 'page'] as const)('payment countdown: %s', (kind) => {
  it.each([0, 15, -15])('keeps the QR code and polls with %i minutes of device skew', async (minutes) => {
    skew = minutes * 60_000
    vi.setSystemTime(start + skew)
    expiresAt = new Date(start + 600_000).toISOString()
    const wrapper = await open(kind)
    expect(wrapper.find('canvas').exists()).toBe(true)
    expect(wrapper.text()).toContain('10:00')
    await vi.advanceTimersByTimeAsync(6000)
    expect(wrapper.text()).toContain('09:54')
    expect(getOrder).toHaveBeenCalledTimes(3)
    expect(getOrder).toHaveBeenLastCalledWith(42)
    expect(wrapper.emitted('settled')).toBeUndefined()
  })

  it('catches up after timers were suspended in popup mode', async () => {
    qrCode = ''
    const wrapper = await open(kind)
    expect(wrapper.text()).toContain('02:00')
    vi.setSystemTime(Date.now() + 65_000)
    await vi.advanceTimersByTimeAsync(1000)
    expect(wrapper.text()).toContain('00:54')
  })

  it('expires and stops polling on the first overdue tick when confirmed by the server', async () => {
    qrCode = ''
    const wrapper = await open(kind)
    vi.setSystemTime(Date.now() + 121_000)
    getOrder.mockResolvedValue(response('EXPIRED'))
    await vi.advanceTimersByTimeAsync(1000)
    expect(wrapper.text()).toContain('payment.qr.expired')
    expect(vi.getTimerCount()).toBe(0)
  })

  it('keeps polling at zero and accepts payment while expiry is still pending', async () => {
    const wrapper = await open(kind)
    vi.setSystemTime(start + 119_000)
    await vi.advanceTimersByTimeAsync(1000)
    expect(wrapper.text()).toContain('00:00')
    expect(wrapper.text()).not.toContain('payment.qr.expired')
    expect(wrapper.emitted('settled')).toBeUndefined()
    getOrder.mockResolvedValue(response('PAID'))
    await vi.advanceTimersByTimeAsync(3000)
    if (kind === 'page') {
      expect(push).toHaveBeenCalledWith({ path: '/payment/result', query: { order_id: '42', status: 'success' } })
    } else {
      expect(wrapper.emitted('success')).toHaveLength(1)
    }
    expect(vi.getTimerCount()).toBe(0)
  })

  it('stops polling when a payment succeeds just before the deadline', async () => {
    skew = 900_000
    vi.setSystemTime(start + skew)
    const wrapper = await open(kind)
    vi.setSystemTime(start + skew + 118_000)
    getOrder.mockResolvedValue(response('COMPLETED'))
    await vi.advanceTimersByTimeAsync(1000)
    if (kind === 'page') expect(push).toHaveBeenCalledTimes(1)
    else expect(wrapper.text()).toContain('payment.result.success')
    expect(vi.getTimerCount()).toBe(0)
  })

  it('stops on cancellation even with time remaining', async () => {
    const wrapper = await open(kind)
    getOrder.mockResolvedValue(response('CANCELLED'))
    await vi.advanceTimersByTimeAsync(3000)
    expect(wrapper.text()).toContain('payment.qr.cancelled')
    expect(wrapper.find('canvas').exists()).toBe(false)
    expect(vi.getTimerCount()).toBe(0)
  })

  it('still counts down normally in popup mode', async () => {
    qrCode = ''
    const wrapper = await open(kind)
    await vi.advanceTimersByTimeAsync(1000)
    expect(wrapper.text()).toContain('01:59')
  })
})

it('keeps the QR code while the clock is unavailable and can sync from a legacy Date header', async () => {
  skew = 900_000
  vi.setSystemTime(start + skew)
  const data = { id: 42, status: 'PENDING', expires_at: expiresAt }
  getOrder.mockResolvedValueOnce({ data }).mockResolvedValueOnce({
    data, headers: { date: new Date(start + 3000).toUTCString() },
  })
  const wrapper = await open('panel')
  expect(wrapper.find('canvas').exists()).toBe(true)
  expect(wrapper.text()).toContain('--:--')
  await vi.advanceTimersByTimeAsync(3000)
  expect(wrapper.text()).toContain('01:57')
  expect(wrapper.emitted('settled')).toBeUndefined()
})

it('ignores an old response after closing and reopening the dialog', async () => {
  let resolve!: (order: ReturnType<typeof response>) => void
  getOrder.mockReturnValueOnce(new Promise((done) => { resolve = done }))
  const wrapper = await open('dialog')
  await vi.advanceTimersByTimeAsync(6000)
  expect(getOrder).toHaveBeenCalledTimes(1)
  await wrapper.setProps({ show: false })
  expect(vi.getTimerCount()).toBe(0)
  await wrapper.setProps({ show: true })
  resolve(response('EXPIRED'))
  await flushPromises()
  expect(wrapper.text()).toContain('01:54')
  await vi.advanceTimersByTimeAsync(3000)
  expect(getOrder).toHaveBeenCalledTimes(3)
})

it('recalibrates when the device clock changes while waiting for payment', async () => {
  const wrapper = await open('panel')
  for (const offset of [900_000, -900_000]) {
    vi.setSystemTime(Date.now() - skew + offset)
    skew = offset
    await vi.advanceTimersByTimeAsync(1000)
    expect(wrapper.text()).toContain(offset > 0 ? '01:59' : '01:58')
    expect(wrapper.emitted('settled')).toBeUndefined()
  }
})
