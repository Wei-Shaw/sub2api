import type { GroupPlatform } from '@/types'

// Shared by generated Codex configs, CC Switch imports, and group editor placeholders.
const defaultModels: Partial<Record<GroupPlatform, string>> = {
  anthropic: 'claude-sonnet-4-6',
  gemini: 'gemini-2.5-pro',
  antigravity: 'claude-sonnet-4-6',
  grok: 'grok-4.5',
  kimi: 'kimi-k2.5',
  zhipu: 'glm-4.7',
  deepseek: 'deepseek-v4-pro',
  minimax: 'MiniMax-M3',
  opencode_go: 'glm-5.3',
  ollama_cloud: 'gpt-oss:120b',
  composite: 'gpt-6.1-sol'
}

export function getCodexDefaultModel(platform: GroupPlatform, catalog: readonly string[] = []): string {
  // OpenAI leaves model selection to the client unless the group specifies it.
  if (platform === 'openai') return ''
  const preferred = Object.prototype.hasOwnProperty.call(defaultModels, platform) ? defaultModels[platform]! : ''
  return catalog.includes(preferred) ? preferred : catalog[0] || preferred
}

export function getCodexDefaultReviewModel(platform: GroupPlatform, model?: string): string {
  if (platform === 'openai') return ''
  return model?.trim() || getCodexDefaultModel(platform)
}
