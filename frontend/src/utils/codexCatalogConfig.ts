export function parseCodexCatalogModelSlugs(content: string | null | undefined): string[] {
  if (!content) return []
  try {
    const payload: unknown = JSON.parse(content)
    if (typeof payload !== 'object' || payload === null || !('models' in payload)) return []
    const models = (payload as { models?: unknown }).models
    if (!Array.isArray(models)) return []
    return models.flatMap((model) => {
      if (typeof model !== 'object' || model === null || !('slug' in model)) return []
      const slug = typeof model.slug === 'string' ? model.slug.trim() : ''
      return slug ? [slug] : []
    })
  } catch {
    return []
  }
}
