import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { ref } from 'vue'

import TokenUsageTrend from '../TokenUsageTrend.vue'

const messages: Record<string, string> = {
  'admin.dashboard.tokenUsageTrend': 'Token Usage Trend',
  'admin.dashboard.noDataAvailable': 'No data available',
  'admin.dashboard.input': 'Input',
  'admin.dashboard.output': 'Output',
  'admin.dashboard.actualCost': 'Actual',
  'admin.dashboard.standardCost': 'Standard',
  'usage.cacheCreationTokensLabel': 'Cache Creation',
  'usage.cacheReadTokensLabel': 'Cache Read',
  'usage.cacheHitRate': 'Cache hit rate',
}

const locale = ref('en')
const russianMessages: Record<string, string> = {
  'admin.dashboard.input': 'Входные',
  'admin.dashboard.output': 'Выходные',
  'admin.dashboard.actualCost': 'Списано',
  'admin.dashboard.standardCost': 'По базовому тарифу',
  'usage.cacheCreationTokensLabel': 'Создание кэша',
  'usage.cacheReadTokensLabel': 'Чтение кэша',
  'usage.cacheHitRate': 'Доля попаданий в кэш',
}

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => (locale.value === 'ru' ? russianMessages[key] : messages[key]) ?? key,
      locale,
    }),
  }
})

vi.mock('vue-chartjs', () => ({
  Line: {
    name: 'TokenUsageLineStub',
    props: ['data', 'options'],
    template: '<div class="chart-data">{{ JSON.stringify(data) }}</div>',
  },
}))

describe('TokenUsageTrend', () => {
  it('calculates cache hit rate against all prompt tokens', () => {
    const wrapper = mount(TokenUsageTrend, {
      props: {
        trendData: [
          {
            date: '2026-05-08',
            requests: 1,
            input_tokens: 500,
            output_tokens: 100,
            cache_creation_tokens: 0,
            cache_read_tokens: 1500,
            cost: 0.01,
            actual_cost: 0.005,
          },
        ],
      },
      global: {
        stubs: {
          LoadingSpinner: true,
        },
      },
    })

    const chartData = JSON.parse(wrapper.find('.chart-data').text())
    const hitRateDataset = chartData.datasets.find(
      (dataset: { label: string }) => dataset.label === 'Cache hit rate'
    )
    // Hit rate = 1500 / (500 + 1500 + 0) * 100 = 75%
    expect(hitRateDataset.data[0]).toBe(75)
  })

  it('returns 0 hit rate when all prompt tokens are zero', () => {
    const wrapper = mount(TokenUsageTrend, {
      props: {
        trendData: [
          {
            date: '2026-05-08',
            requests: 0,
            input_tokens: 0,
            output_tokens: 0,
            cache_creation_tokens: 0,
            cache_read_tokens: 0,
            cost: 0,
            actual_cost: 0,
          },
        ],
      },
      global: {
        stubs: {
          LoadingSpinner: true,
        },
      },
    })

    const chartData = JSON.parse(wrapper.find('.chart-data').text())
    const hitRateDataset = chartData.datasets.find(
      (dataset: { label: string }) => dataset.label === 'Cache hit rate'
    )
    expect(hitRateDataset.data[0]).toBe(0)
  })

  it('includes cache_creation_tokens in denominator for Anthropic models', () => {
    const wrapper = mount(TokenUsageTrend, {
      props: {
        trendData: [
          {
            date: '2026-05-08',
            requests: 1,
            input_tokens: 200,
            output_tokens: 50,
            cache_creation_tokens: 300,
            cache_read_tokens: 500,
            cost: 0.02,
            actual_cost: 0.01,
          },
        ],
      },
      global: {
        stubs: {
          LoadingSpinner: true,
        },
      },
    })

    const chartData = JSON.parse(wrapper.find('.chart-data').text())
    const hitRateDataset = chartData.datasets.find(
      (dataset: { label: string }) => dataset.label === 'Cache hit rate'
    )
    // Hit rate = 500 / (200 + 500 + 300) * 100 = 50%
    expect(hitRateDataset.data[0]).toBe(50)
  })

  it('localizes chart dates, numbers and spend when the locale changes', async () => {
    const wrapper = mount(TokenUsageTrend, {
      props: {
        trendData: [{
          date: '2026-05-08 14:00', requests: 1, input_tokens: 500, output_tokens: 100,
          cache_creation_tokens: 0, cache_read_tokens: 1500, cost: 0.01, actual_cost: 0.005,
        }],
      },
    })
    try {
      const chart = wrapper.getComponent({ name: 'TokenUsageLineStub' })
      const footer = () => chart.props('options').plugins.tooltip.callbacks.footer([{ dataIndex: 0 }])
      const label = (dataset: { label: string; yAxisID?: string }, raw: number) =>
        chart.props('options').plugins.tooltip.callbacks.label({ dataset, raw })

      expect(chart.props('data').labels).toEqual(['2026-05-08 14:00'])
      expect(footer()).toBe('Actual: $0.0050 | Standard: $0.010')
      expect(label({ label: 'Cache Read' }, 1500)).toBe('Cache Read: 1.50K')

      locale.value = 'ru'
      await wrapper.vm.$nextTick()
      expect(chart.props('data').labels).toEqual(['08.05.2026, 14:00'])
      expect(chart.props('data').datasets.map((dataset: { label: string }) => dataset.label)).toEqual([
        'Входные', 'Выходные', 'Создание кэша', 'Чтение кэша', 'Доля попаданий в кэш',
      ])
      expect(footer()).toBe('Списано: 0,0050 $ | По базовому тарифу: 0,010 $')
      expect(label({ label: 'Чтение кэша' }, 1500)).toBe('Чтение кэша: 1,50 тыс.')
      expect(label({ label: 'Доля попаданий в кэш', yAxisID: 'yPercent' }, 75))
        .toBe('Доля попаданий в кэш: 75,0 %')
    } finally {
      locale.value = 'en'
      wrapper.unmount()
    }
  })
})