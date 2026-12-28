import { apiClient } from '../client'

export interface SessionRow {
  id: string
  label: string
  user_id: number
  user: string
  key_name: string
  client: string
  latest: string
  prompt: string
  turns: number
  requests: number
  tools: number
  failures: number
  live: boolean
}

export interface SessionPage {
  enabled: boolean
  retention_days: number
  max_storage_mb: number
  dropped: number
  items: SessionRow[]
  more: boolean
}

export interface ToolCall {
  id: string
  name: string
  preview: string
  arguments?: string
  result?: string
  result_id?: string
  is_error?: boolean
}

export interface RequestRow {
  id: string
  request_id?: string
  session: string
  client_session?: string
  label: string
  user_id: number
  user: string
  key_id: number
  key_name: string
  group_id: number
  client: string
  agent?: string
  auxiliary: boolean
  websocket: boolean
  started: string
  duration_ms: number
  first_byte_ms: number
  live: boolean
  status: number
  failed: boolean
  attempts: number
  account_id: number
  model: string
  upstream_model: string
  prompt: string
  message_count: number
  incremental: boolean
  answer: string
  answer_truncated?: boolean
  tools: ToolCall[]
  input: number
  cached: number
  output: number
  no_body: boolean
}

// Packet payloads and message text stay behind the audited detail endpoint.
export type TrafficRow = Omit<
  RequestRow,
  | 'prompt'
  | 'answer'
  | 'answer_truncated'
  | 'message_count'
  | 'incremental'
  | 'tools'
  | 'first_byte_ms'
  | 'cached'
  | 'label'
  | 'client_session'
> & {
  route?: string
}
export interface TrafficPage {
  enabled: boolean
  all_groups: boolean
  retention_days: number
  dropped: number
  items: TrafficRow[]
  next: string
}

export interface Packet {
  method?: string
  url?: string
  protocol?: string
  status?: number
  headers: Record<string, string[]> | null
  body?: string
  size: number
  omitted?: string
  truncated?: boolean
  unchanged?: boolean
}

export interface Attempt {
  account_id: number
  sent: Packet
  returned: Packet
  first_byte_ms: number
  duration_ms: number
  failed?: boolean
}

export interface Reply {
  text: string
  thinking?: string
  encrypted?: boolean
  tools: ToolCall[]
  stop?: string
  events: number
  model?: string
  input: number
  cached: number
  output: number
}

export interface RequestDetail {
  summary: RequestRow
  packets?: { received: Packet; attempts: Attempt[] }
  replies: Reply[]
}

export interface UsageRow {
  previous: boolean
  user_id: number
  user: string
  group_id: number
  group: string
  key_id: number
  key_name: string
  platform: string
  model: string
  coding: boolean
  requests: number
  failures: number
  input: number
  cached: number
  output: number
  duration_ms: number
  last_used: string
}

export interface ModelPrice {
  prefix: string
  input: number
  cached: number
  output: number
}

export interface UsagePage {
  items: UsageRow[]
  pending: number
  catalog: Record<string, ModelPrice>
}

export interface SessionQuery {
  hours: number
  user_id: number
  client: string
  q: string
  live: boolean
  limit: number
}

const base = '/admin/sessions'
async function get<T>(path: string, params?: object, signal?: AbortSignal): Promise<T> {
  const { data } = await apiClient.get<T>(base + path, { params, signal })
  return data
}

export const sessionsAPI = {
  traffic: (
    params: SessionQuery & { before: string; hide_auxiliary: boolean },
    signal?: AbortSignal
  ) => get<TrafficPage>('/traffic', params, signal),
  list: (params: SessionQuery, signal?: AbortSignal) => get<SessionPage>('', params, signal),
  users: () => get<{ id: number; name: string }[]>('/users'),
  history: (id: string, hours: number, before?: string, signal?: AbortSignal) =>
    get<{ items: RequestRow[]; more: boolean }>(
      '/history/' + encodeURIComponent(id),
      { hours, before },
      signal
    ),
  detail: (id: string, signal?: AbortSignal) =>
    get<RequestDetail>('/requests/' + encodeURIComponent(id), undefined, signal),
  usage: (from: string, to: string, signal?: AbortSignal) =>
    get<UsagePage>('/usage', { from, to }, signal),
  prices: () => get<ModelPrice[]>('/prices'),
  async savePrices(prices: ModelPrice[]): Promise<ModelPrice[]> {
    const { data } = await apiClient.put<ModelPrice[]>(base + '/prices', prices)
    return data
  }
}
export default sessionsAPI
