import { describe, expect, it } from 'vitest'

import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import { buildDeleteModelPayload, buildRenameModelPayload } from '../modelProbePayload'

// 改模型名（2026-11-26）：请求体由这个纯函数算，所以三件事必须钉死 ——
//   1) 改主模型发 primary_model、改扩展模型发整份 extra_models（后端是整份覆盖）；
//   2) 有同名探针要一起改名，否则留下一条指向不存在模型的孤儿行，下次保存整单报错；
//   3) 空 / 同名 / 重名 / 不在清单四种情况必须拒绝，且不要产生半个 payload。
function monitor(patch: Partial<ChannelMonitor> = {}): ChannelMonitor {
  return {
    id: 9,
    name: 'codex-官方0.1折',
    provider: 'openai',
    primary_model: 'gpt-6.2-astra',
    extra_models: ['gpt-5.5', 'gpt-6-sol'],
    model_probes: [],
    ...patch,
  } as unknown as ChannelMonitor
}

describe('buildRenameModelPayload', () => {
  it('改扩展模型：只发整份 extra_models，主模型不动、不产生多余的 model_probes', () => {
    const result = buildRenameModelPayload(monitor(), 'gpt-5.5', 'gpt-5.5-astro')
    expect(result.ok).toBe(true)
    if (!result.ok) return
    expect(result.payload.primary_model).toBeUndefined()
    expect(result.payload.extra_models).toEqual(['gpt-5.5-astro', 'gpt-6-sol'])
    expect(result.payload.model_probes).toBeUndefined()
  })

  it('改主模型：发 primary_model，扩展模型一个字都不动', () => {
    const result = buildRenameModelPayload(monitor(), 'gpt-6.2-astra', 'gpt-6.2-sol')
    expect(result.ok).toBe(true)
    if (!result.ok) return
    expect(result.payload.primary_model).toBe('gpt-6.2-sol')
    expect(result.payload.extra_models).toBeUndefined()
  })

  it('同名探针跟着改名，别的模型探针原样带回且 api_key 发空串（= 不改动已存的 key）', () => {
    const m = monitor({
      model_probes: [
        { model: 'gpt-5.5', provider: 'openai', endpoint: 'https://a.example.com', api_key: '', follow_channel: false },
        { model: 'gpt-6-sol', follow_channel: true },
      ],
    })
    const result = buildRenameModelPayload(m, 'gpt-5.5', 'gpt-5.5-astro')
    expect(result.ok).toBe(true)
    if (!result.ok) return
    expect(result.payload.model_probes).toEqual([
      { model: 'gpt-5.5-astro', provider: 'openai', endpoint: 'https://a.example.com', api_key: '', follow_channel: false },
      { model: 'gpt-6-sol', provider: undefined, endpoint: '', api_key: '', follow_channel: true },
    ])
  })

  it('四种拒绝：空 / 同名 / 重名 / 不在清单（配额占位符 quota 不算模型）', () => {
    expect(buildRenameModelPayload(monitor(), 'gpt-5.5', '   ')).toEqual({ ok: false, reason: 'empty' })
    expect(buildRenameModelPayload(monitor(), 'gpt-5.5', 'gpt-5.5')).toEqual({ ok: false, reason: 'same' })
    expect(buildRenameModelPayload(monitor(), 'gpt-5.5', 'gpt-6-sol')).toEqual({ ok: false, reason: 'duplicate' })
    expect(buildRenameModelPayload(monitor(), 'not-exist', 'x')).toEqual({ ok: false, reason: 'missing' })
    expect(
      buildRenameModelPayload(monitor({ primary_model: 'quota', extra_models: [] }), 'quota', 'x'),
    ).toEqual({ ok: false, reason: 'missing' })
  })

  it('删除扩展模型：从 extra_models 去掉，并把它的专属探针一起删掉', () => {
    const m = monitor({
      model_probes: [
        { model: 'gpt-5.5', provider: 'openai', endpoint: 'https://a.example.com', follow_channel: false },
        { model: 'gpt-6-sol', follow_channel: true },
      ],
    })
    const result = buildDeleteModelPayload(m, 'gpt-5.5')
    expect(result.ok).toBe(true)
    if (!result.ok) return
    expect(result.payload.extra_models).toEqual(['gpt-6-sol'])
    // 只留另一条探针；被删模型的探针必须一起没，否则下次保存整条渠道会 400
    expect(result.payload.model_probes).toEqual([
      { model: 'gpt-6-sol', provider: undefined, endpoint: '', api_key: '', follow_channel: true },
    ])
    expect(result.payload.primary_model).toBeUndefined()
  })

  it('删没有专属探针的模型：只发 extra_models，不碰 model_probes', () => {
    const result = buildDeleteModelPayload(monitor(), 'gpt-6-sol')
    expect(result.ok).toBe(true)
    if (!result.ok) return
    expect(result.payload.extra_models).toEqual(['gpt-5.5'])
    expect(result.payload.model_probes).toBeUndefined()
  })

  it('主模型不能删、不在清单的模型不能删', () => {
    expect(buildDeleteModelPayload(monitor(), 'gpt-6.2-astra')).toEqual({ ok: false, reason: 'primary' })
    expect(buildDeleteModelPayload(monitor(), 'not-exist')).toEqual({ ok: false, reason: 'missing' })
  })

  it('前后空格会被裁掉：改名后不会在清单里留下「带空格的模型名」', () => {
    const result = buildRenameModelPayload(monitor(), ' gpt-5.5 ', '  gpt-5.5-astro  ')
    expect(result.ok).toBe(true)
    if (!result.ok) return
    expect(result.payload.extra_models).toEqual(['gpt-5.5-astro', 'gpt-6-sol'])
  })
})
