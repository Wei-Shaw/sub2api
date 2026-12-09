import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'

const ipGeoMocks = vi.hoisted(() => ({
  getEntry: vi.fn(() => ({ status: 'idle' as const })),
  fetchOne: vi.fn(),
  fetchBatch: vi.fn(),
}))

vi.mock('@/utils/ipGeoLookup', () => ipGeoMocks)
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() }) }))

import UsageTable from '../UsageTable.vue'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

// 只渲染「销售倍率」这一格：本用例只关心它显示什么。
const DataTableStub = {
  props: ['data'],
  template: `
    <div>
      <div v-for="row in data" :key="row.request_id">
        <slot name="cell-rate_multiplier" :row="row" />
      </div>
    </div>
  `,
}

const mountWithRows = (rows: Array<Record<string, unknown>>) =>
  mount(UsageTable, {
    props: { data: rows, loading: false, columns: [] },
    global: { stubs: { DataTable: DataTableStub, EmptyState: true, Icon: true, Teleport: true } },
  })

describe('admin UsageTable sales multiplier column', () => {
  it('renders the per-request rate_multiplier returned by the backend', () => {
    const wrapper = mountWithRows([
      { request_id: 'req-user-rate', rate_multiplier: 0.35 },
      { request_id: 'req-group-rate', rate_multiplier: 1.5 },
    ])

    const cells = wrapper.findAll('[data-testid="sales-multiplier"]')
    expect(cells).toHaveLength(2)
    expect(cells[0].text()).toBe('0.35')
    expect(cells[1].text()).toBe('1.50')
  })

  it('shows the database default (1) instead of a dash when the field is absent', () => {
    // usage_logs.rate_multiplier 是 NOT NULL DEFAULT 1，历史行也是 1；
    // 缺字段只可能是接口还没返回，显示成「—」会与「倍率真的是 1」混淆。
    const wrapper = mountWithRows([{ request_id: 'req-missing-rate' }])

    const cell = wrapper.get('[data-testid="sales-multiplier"]')
    expect(cell.text()).toBe('1.00')
  })
})
