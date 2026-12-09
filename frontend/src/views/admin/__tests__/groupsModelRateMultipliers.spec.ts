import { describe, expect, it } from 'vitest'

import {
  collectGroupModelsFromChannels,
  createModelRateMultiplierRows,
  findNegativeModelRateMultiplier,
  mergeDetectedModelRows,
  serializeModelRateMultipliers
} from '../groupsModelRateMultipliers'

describe('model rate multiplier rows', () => {
  it('reads the API object into sorted rows and keeps zero multipliers', () => {
    const rows = createModelRateMultiplierRows({ 'gpt-4o': 1.5, 'claude-haiku': 0, '': 2 })

    expect(rows).toEqual([
      { model: 'claude-haiku', multiplier: 0 },
      { model: 'gpt-4o', multiplier: 1.5 }
    ])
    expect(createModelRateMultiplierRows(null)).toEqual([])
  })

  it('serializes only named models with a filled, non-negative multiplier', () => {
    expect(
      serializeModelRateMultipliers([
        { model: 'gpt-4o', multiplier: 1.5 },
        { model: 'claude-haiku', multiplier: 0 },
        { model: 'free-model', multiplier: '2' },
        { model: '  spaced-model  ', multiplier: 3 },
        { model: 'blank-rate', multiplier: null },
        { model: 'empty-rate', multiplier: '' },
        { model: 'negative', multiplier: -1 },
        { model: '', multiplier: 9 }
      ])
    ).toEqual({
      'gpt-4o': 1.5,
      'claude-haiku': 0,
      'free-model': 2,
      'spaced-model': 3
    })
  })

  it('finds the first negative multiplier so saving can be blocked', () => {
    expect(
      findNegativeModelRateMultiplier([
        { model: 'gpt-4o', multiplier: 1 },
        { model: 'bad-model', multiplier: '-0.5' }
      ])
    ).toBe('bad-model')
    expect(findNegativeModelRateMultiplier([{ model: 'gpt-4o', multiplier: 0 }])).toBeNull()
  })
})

describe('detect group models from channels', () => {
  const channels = [
    {
      group_ids: [42],
      restrict_models: true,
      model_pricing: [{ models: ['gpt-4o', 'gpt-4o-mini'] }, { models: ['gpt-4o'] }]
    },
    {
      group_ids: [42],
      restrict_models: false,
      model_pricing: [{ models: ['claude-haiku'] }]
    },
    { group_ids: [99], restrict_models: true, model_pricing: [{ models: ['other'] }] }
  ]

  it('collects the deduplicated, sorted models of the channels bound to the group', () => {
    const detection = collectGroupModelsFromChannels(channels, 42)

    expect(detection.models).toEqual(['claude-haiku', 'gpt-4o', 'gpt-4o-mini'])
    expect(detection.channelCount).toBe(2)
    expect(detection.restrictedChannelCount).toBe(1)
  })

  it('returns an empty result when the group has no channel or no pricing', () => {
    expect(collectGroupModelsFromChannels(channels, 7)).toEqual({
      models: [],
      channelCount: 0,
      restrictedChannelCount: 0
    })
    expect(
      collectGroupModelsFromChannels([{ group_ids: [42], model_pricing: [] }], 42)
    ).toEqual({ models: [], channelCount: 1, restrictedChannelCount: 0 })
    expect(collectGroupModelsFromChannels(null, 42).models).toEqual([])
  })

  it('adds only missing rows and never overwrites a filled multiplier', () => {
    const existing = [
      { model: 'gpt-4o', multiplier: 1.5 as number | string | null },
      { model: 'claude-haiku', multiplier: 0 as number | string | null }
    ]
    const merged = mergeDetectedModelRows(existing, [
      'gpt-4o',
      'GPT-4O-MINI',
      'claude-haiku',
      'gpt-4o-mini'
    ])

    expect(merged.added).toBe(1)
    expect(merged.rows).toEqual([
      { model: 'gpt-4o', multiplier: 1.5 },
      { model: 'claude-haiku', multiplier: 0 },
      { model: 'GPT-4O-MINI', multiplier: null }
    ])
    // 输入行数组不被就地修改
    expect(existing).toHaveLength(2)
  })
})
