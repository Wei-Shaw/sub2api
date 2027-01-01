import { computed, ref } from 'vue'
import { usePaymentStore } from '@/stores/payment'
import type { PaymentOrder } from '@/types/payment'

export type PaymentOutcome = 'success' | 'cancelled' | 'expired'

function outcomeFor(status: PaymentOrder['status']): PaymentOutcome | null {
  switch (status) {
    case 'PAID':
    case 'RECHARGING':
    case 'COMPLETED':
      return 'success'
    case 'CANCELLED':
      return 'cancelled'
    case 'EXPIRED':
    case 'FAILED':
      return 'expired'
    default:
      return null
  }
}

export function usePaymentCountdown(
  onSettled: (outcome: PaymentOutcome, order: PaymentOrder) => void,
  verifyPending?: (order: PaymentOrder) => Promise<PaymentOrder>,
) {
  const paymentStore = usePaymentStore()
  const seconds = ref<number | null>(null)
  const countdownDisplay = computed(() => {
    if (seconds.value === null) return '--:--'
    const minutes = Math.floor(seconds.value / 60)
    return String(minutes).padStart(2, '0') + ':' + String(seconds.value % 60).padStart(2, '0')
  })
  let timer: ReturnType<typeof setInterval> | undefined

  function stop() {
    clearInterval(timer)
    timer = undefined
  }

  function start(orderId: number, expiresAt: string) {
    stop()
    seconds.value = null
    if (!orderId) return

    let deadline: number | null = null
    let lastPoll = 0
    let inFlight = false

    // Only the server can settle an order. At zero a payment may still be in flight.
    const current = setInterval(() => {
      const now = Date.now()
      const previous = seconds.value
      if (deadline !== null) seconds.value = Math.max(0, Math.ceil((deadline - now) / 1000))
      if (now - lastPoll >= 3000 || now < lastPoll || (previous && seconds.value === 0)) {
        void poll()
      }
    }, 1000)
    timer = current
    void poll(true)

    async function poll(initial = false) {
      if (inFlight) return
      inFlight = true
      lastPoll = Date.now()
      try {
        let order = await paymentStore.pollOrderStatus(orderId)
        if (!order || timer !== current) return

        // Both timestamps use the server clock. Local time measures only elapsed time
        // between responses, including time spent with suspended browser timers.
        const remaining = Date.parse(order.expires_at || expiresAt) - Date.parse(order.server_time || '')
        if (Number.isFinite(remaining)) {
          deadline = Date.now() + remaining
          seconds.value = Math.max(0, Math.ceil(remaining / 1000))
        }

        // The initial clock sync is read-only. Keep provider checks on normal polls.
        if (!initial && verifyPending && order.status === 'PENDING') {
          order = await verifyPending(order)
          if (timer !== current) return
        }
        const outcome = outcomeFor(order.status)
        if (outcome) {
          stop()
          onSettled(outcome, order)
        }
      } finally {
        inFlight = false
      }
    }
  }

  return { countdownDisplay, start, stop }
}
