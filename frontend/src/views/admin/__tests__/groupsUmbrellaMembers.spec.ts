import { describe, expect, it } from 'vitest'

import {
  buildUmbrellaMemberRows,
  classifyUmbrellaMember,
  pickChangedUmbrellaRows,
  summarizeExcludedUmbrellaGroups
} from '../groupsUmbrellaMembers'

// 2026-11-14 主人两次确认的口径：全部分组只收「余额计费 + 公开 + 启用」，
// **订阅计费（月卡）和专属分组不能出现在里面** —— 所以成员列表里连行都不该有。
const groups = [
  { id: 19, name: 'Claude-官方0.2折', platform: 'anthropic', status: 'active', subscription_type: 'standard', is_exclusive: false, rate_multiplier: 0.02 },
  { id: 7, name: 'codex-官方0.5折', platform: 'openai', status: 'active', subscription_type: 'standard', is_exclusive: false, rate_multiplier: 0.05 },
  { id: 40, name: '月卡-主力-$50', platform: 'composite', status: 'active', subscription_type: 'subscription', is_exclusive: false, rate_multiplier: 1 },
  { id: 43, name: '自用-codex+作图', platform: 'openai', status: 'active', subscription_type: 'standard', is_exclusive: true, rate_multiplier: 0.05 },
  { id: 9, name: '停用的分组', platform: 'openai', status: 'inactive', subscription_type: 'standard', is_exclusive: false, rate_multiplier: 1 },
  { id: 44, name: '全部分组', platform: 'composite', status: 'inactive', subscription_type: 'standard', is_exclusive: false, is_system_default: true, rate_multiplier: 1 }
]

describe('groupsUmbrellaMembers', () => {
  it('classifies standard public active groups as participating', () => {
    expect(classifyUmbrellaMember(groups[0])).toEqual({ participating: true, reason: null })
    // 订阅类型为空按 standard 处理（数据库默认值就是 standard）
    expect(classifyUmbrellaMember({ id: 1, name: 'x', status: 'active', subscription_type: '' })).toEqual({ participating: true, reason: null })
  })

  it('marks subscription, exclusive, inactive and the umbrella itself as non-participating', () => {
    expect(classifyUmbrellaMember(groups[2]).reason).toBe('subscription')
    expect(classifyUmbrellaMember(groups[3]).reason).toBe('exclusive')
    expect(classifyUmbrellaMember(groups[4]).reason).toBe('inactive')
    expect(classifyUmbrellaMember(groups[5]).reason).toBe('self')
  })

  it('lists ONLY participating groups (subscription and exclusive never show up)', () => {
    const rows = buildUmbrellaMemberRows(groups)
    expect(rows.map((r) => r.id)).toEqual([7, 19])
    const names = rows.map((r) => r.name).join(',')
    expect(names).not.toContain('月卡')
    expect(names).not.toContain('自用')
    expect(names).not.toContain('全部分组')
    expect(buildUmbrellaMemberRows(null)).toEqual([])
  })

  it('reports how many were excluded, by reason (for the one-line hint)', () => {
    expect(summarizeExcludedUmbrellaGroups(groups)).toEqual({
      subscription: 1,
      exclusive: 1,
      inactive: 1,
      self: 1
    })
    expect(summarizeExcludedUmbrellaGroups(null)).toEqual({
      subscription: 0,
      exclusive: 0,
      inactive: 0,
      self: 0
    })
  })

  it('only picks rows whose rate actually changed', () => {
    const rows = buildUmbrellaMemberRows(groups)
    rows[0].rate = 0.08
    expect(pickChangedUmbrellaRows(rows)).toEqual([{ id: 7, name: 'codex-官方0.5折', rate: 0.08 }])
    rows[0].rate = -1
    expect(pickChangedUmbrellaRows(rows)).toEqual([])
  })
})
