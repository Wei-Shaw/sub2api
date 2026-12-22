import { describe, expect, it } from 'vitest'
import { getCodexDefaultModel, getCodexDefaultReviewModel } from '@/constants/codexConfig'

describe('Codex platform defaults', () => {
  it.each(['openai', 'typesafe', 'command_code', 'cline', 'unknown-provider', 'constructor', '__proto__'])(
    'has no model defaults for %s', (platform) => {
      expect(getCodexDefaultModel(platform)).toBe('')
      expect(getCodexDefaultReviewModel(platform)).toBe('')
    }
  )

  it('prefers the platform model when available and otherwise uses the first catalog model', () => {
    expect(getCodexDefaultModel('anthropic')).toBe('claude-sonnet-4-6')
    expect(getCodexDefaultModel('grok', ['first', 'grok-4.5'])).toBe('grok-4.5')
    expect(getCodexDefaultModel('composite', ['first', 'second'])).toBe('first')
    expect(getCodexDefaultModel('ollama_cloud', ['first'])).toBe('first')
    expect(getCodexDefaultModel('command_code', ['first'])).toBe('first')
    expect(getCodexDefaultModel('openai', ['first'])).toBe('')
  })

  it('uses the selected model for review except on OpenAI', () => {
    expect(getCodexDefaultReviewModel('anthropic', ' selected ')).toBe('selected')
    expect(getCodexDefaultReviewModel('openai', 'selected')).toBe('')
  })
})
