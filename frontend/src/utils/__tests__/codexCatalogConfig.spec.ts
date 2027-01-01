import { describe, expect, it } from 'vitest'
import { parseCodexCatalogModelSlugs } from '@/utils/codexCatalogConfig'

describe('parseCodexCatalogModelSlugs', () => {
  it('keeps model order and ignores reasoning metadata and invalid slugs', () => {
    const content = JSON.stringify({
      models: [
        { slug: ' custom ', default_reasoning_level: 'high', supported_reasoning_levels: [{ effort: 'high' }] },
        null, {}, { slug: 1 }, { slug: '  ' },
        { slug: 'glm-5.3' }
      ]
    })
    expect(parseCodexCatalogModelSlugs(content)).toEqual(['custom', 'glm-5.3'])
  })

  it.each([null, '', 'invalid', '{}', '{"models":{}}'])('ignores invalid catalogs (%s)', (content) => {
    expect(parseCodexCatalogModelSlugs(content)).toEqual([])
  })
})
