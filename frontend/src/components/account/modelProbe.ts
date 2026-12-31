import { buildApiUrl } from '@/api/client'

export type ProbeResult = 'passed' | 'unsupported' | 'denied' | 'limited' | 'auth' | 'failed' | 'timeout'

function failure(status: number, message = ''): ProbeResult {
  if (status === 429 || /rate_limit_exceeded/i.test(message)) return 'limited'
  if (status === 401) return 'auth'
  if (status === 403) return 'denied'
  if (/model_not_found|unsupported_model|model is not supported/i.test(message)) return 'unsupported'
  return 'failed'
}

// The admin endpoint can return a successful HTTP handshake followed by an SSE error.
export function readProbe(body: string): ProbeResult {
  let output = false
  for (const line of body.split(/\r?\n/)) {
    if (!line.startsWith('data:')) continue
    const event = JSON.parse(line.slice(5))
    if (event.type === 'error' || event.error) {
      const message = String(event.error || '')
      return failure(Number(message.match(/API returned (\d{3})/)?.[1]), message)
    }
    if (event.type === 'content' && event.text?.trim()) output = true
    if (event.type === 'test_complete') return output && event.success === true ? 'passed' : 'failed'
  }
  return 'failed'
}

export async function probeModel(id: number, model: string, signal: AbortSignal): Promise<ProbeResult> {
  const request = new AbortController()
  const abort = () => request.abort()
  signal.addEventListener('abort', abort)
  const timer = setTimeout(abort, 60000)
  try {
    const response = await fetch(buildApiUrl(`/admin/accounts/${id}/test`), {
      method: 'POST',
      headers: {
        Authorization: `Bearer ${localStorage.getItem('auth_token')}`,
        'Content-Type': 'application/json'
      },
      body: JSON.stringify({ model_id: model, mode: 'default' }),
      signal: request.signal
    })
    return response.ok ? readProbe(await response.text()) : failure(response.status)
  } catch {
    return request.signal.aborted ? 'timeout' : 'failed'
  } finally {
    clearTimeout(timer)
    signal.removeEventListener('abort', abort)
  }
}
