import type { Packet } from '@/api/admin/sessions'

export function headerText(v: Packet) {
  let path = v.url
  if (v.url) {
    try {
      const u = new URL(v.url)
      path = u.pathname + u.search
    } catch {
      /* relative request target */
    }
  }
  const reason: Record<number, string> = {
    101: 'Switching Protocols',
    200: 'OK',
    201: 'Created',
    204: 'No Content',
    400: 'Bad Request',
    401: 'Unauthorized',
    403: 'Forbidden',
    404: 'Not Found',
    408: 'Request Timeout',
    409: 'Conflict',
    413: 'Content Too Large',
    422: 'Unprocessable Entity',
    429: 'Too Many Requests',
    500: 'Internal Server Error',
    502: 'Bad Gateway',
    503: 'Service Unavailable',
    504: 'Gateway Timeout'
  }
  const proto = v.protocol || 'HTTP/1.1'
  const first = v.method
    ? [v.method, path, proto].join(' ')
    : v.status
      ? [proto, v.status, proto === 'HTTP/1.1' ? reason[v.status] : ''].join(' ').trim()
      : ''
  const rows = Object.entries(v.headers || {}).flatMap(([k, values]) =>
    values.map((val) => k + ': ' + val)
  )
  return [first, ...rows].filter(Boolean).join('\r\n')
}

export function headerRows(current: Packet, before?: Packet) {
  const entries = (v?: Packet) =>
    new Map(
      Object.entries(v?.headers || {}).map(([name, values]) => [
        name.toLowerCase(),
        { name, value: values.join('\n') }
      ])
    )
  const a = entries(before),
    b = entries(current)
  return Array.from(new Set([...a.keys(), ...b.keys()]))
    .sort()
    .map((k) => {
      const prev = a.get(k),
        next = b.get(k)
      const changed = !!before && prev?.value !== next?.value
      return {
        name: next?.name || prev?.name || k,
        value: next?.value,
        old: changed ? prev?.value : undefined,
        changed
      }
    })
}

export function curl(packet: Packet, original: Packet) {
  const quote = (s: string) => "'" + s.replace(/'/g, "'\\''") + "'"
  const skip =
    /^(host|connection|content-length|content-encoding|transfer-encoding|accept-encoding|upgrade|sec-websocket-.*)$/i
  const args = ['curl -sN', '--url ' + quote(packet.url || '')]
  for (const [name, values] of Object.entries(packet.headers || {})) {
    if (!skip.test(name)) for (const v of values) args.push('-H ' + quote(name + ': ' + v))
  }
  const raw = packet.unchanged ? original.body : packet.body
  if (raw) args.push('--data-binary ' + quote(raw))
  return args.join(' \\\n  ')
}

export function json(raw: string): unknown {
  try {
    return JSON.parse(raw)
  } catch {
    return undefined
  }
}

export function isObject(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v)
}

export type View = 'pretty' | 'wrap' | 'raw'
export function format(raw: string, mode: View) {
  if (mode === 'raw') return raw
  const value = json(raw)
  const render = (v: unknown) => {
    try {
      const str = JSON.stringify(v, null, 2)
      return mode === 'wrap'
        ? str.replace(
            /\\(\\|n|t|r|")/g,
            (_, c: string) => ({ n: '\n', t: '\t', r: '\r', '"': '"', '\\': '\\' })[c] || c
          )
        : str
    } catch {
      return raw
    }
  }
  if (value !== undefined) return render(value)
  return raw
    .split('\n')
    .map((line) => {
      if (!line.startsWith('data:')) return line
      const event = json(line.slice(5).trim())
      return event === undefined ? line : 'data: ' + render(event)
    })
    .join('\n')
}

export function preview(raw: string) {
  const value = json(raw)
  if (value === undefined) return raw.length > 65536 ? raw.slice(0, 65536) + '…' : raw
  try {
    return JSON.stringify(
      value,
      (_k, v) => (typeof v === 'string' && v.length > 4000 ? v.slice(0, 4000) + '…' : v),
      2
    )
  } catch {
    return raw.slice(0, 65536)
  }
}

export function escaped(raw: string) {
  return raw.replace(/[&<>]/g, (c) => (c === '&' ? '&amp;' : c === '<' ? '&lt;' : '&gt;'))
}

// All untrusted text, including unmatched substrings, is escaped before spans
// are inserted. Large documents use plain text to limit DOM size.
export function highlight(raw: string) {
  const text = escaped(raw)
  if (text.length > 180000) return text
  return text.replace(
    /"(?:[^"\\]|\\.)*"(\s*:)?|\b(?:true|false|null)\b|-?\b\d+(?:\.\d+)?(?:[Ee][+-]?\d+)?\b/g,
    (token: string, key: string) => {
      const style = key
        ? 'text-primary-700 dark:text-primary-400'
        : token.startsWith('"')
          ? 'text-amber-800 dark:text-amber-300'
          : 'text-purple-700 dark:text-purple-300'
      return '<span class="' + style + '">' + token + '</span>'
    }
  )
}
