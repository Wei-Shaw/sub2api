import { describe, expect, it } from 'vitest'

import enAdminAccounts from '../locales/en/admin/accounts'
import enAdminChannels from '../locales/en/admin/channels'
import enAdminOps from '../locales/en/admin/ops'
import enAdminOverview from '../locales/en/admin/overview'
import enAdminResources from '../locales/en/admin/resources'
import enAdminSettings from '../locales/en/admin/settings'
import enCommon from '../locales/en/common'
import enDashboard from '../locales/en/dashboard'
import enLanding from '../locales/en/landing'
import enMisc from '../locales/en/misc'
import ruAdminAccounts from '../locales/ru/admin/accounts'
import ruAdminAudit from '../locales/ru/admin/audit'
import ruAdminChannels from '../locales/ru/admin/channels'
import ruAdminOps from '../locales/ru/admin/ops'
import ruAdminOverview from '../locales/ru/admin/overview'
import ruAdminPlugins from '../locales/ru/admin/plugins'
import ruAdminPromptAudit from '../locales/ru/admin/promptAudit'
import ruAdminResources from '../locales/ru/admin/resources'
import ruAdminSettings from '../locales/ru/admin/settings'
import ruBatchImage from '../locales/ru/batchImage'
import ruChannelMonitorV2 from '../locales/ru/channelMonitorV2'
import ruCommon from '../locales/ru/common'
import ruDashboard from '../locales/ru/dashboard'
import ruLanding from '../locales/ru/landing'
import ruMisc from '../locales/ru/misc'
import zhAdminAccounts from '../locales/zh/admin/accounts'
import zhAdminChannels from '../locales/zh/admin/channels'
import zhAdminOps from '../locales/zh/admin/ops'
import zhAdminOverview from '../locales/zh/admin/overview'
import zhAdminResources from '../locales/zh/admin/resources'
import zhAdminSettings from '../locales/zh/admin/settings'
import zhCommon from '../locales/zh/common'
import zhDashboard from '../locales/zh/dashboard'
import zhLanding from '../locales/zh/landing'
import zhMisc from '../locales/zh/misc'

// locales/{zh,en,ru}/index.ts 与 admin/index.ts 使用对象展开聚合各域模块，
// 展开模块之间若出现同名顶层键会静默覆盖。本测试将该风险固化为显式失败。
type Modules = Record<string, Record<string, unknown>>

function collisions(modules: Modules): string[] {
  const seen = new Map<string, string>()
  const out: string[] = []
  for (const [name, mod] of Object.entries(modules)) {
    for (const key of Object.keys(mod)) {
      const prev = seen.get(key)
      if (prev) {
        out.push(`"${key}" in both ${prev} and ${name}`)
      } else {
        seen.set(key, name)
      }
    }
  }
  return out
}

const roots: Record<string, Modules> = {
  zh: { landing: zhLanding, common: zhCommon, dashboard: zhDashboard, misc: zhMisc },
  en: { landing: enLanding, common: enCommon, dashboard: enDashboard, misc: enMisc },
  ru: {
    landing: ruLanding,
    common: ruCommon,
    dashboard: ruDashboard,
    channelMonitorV2: ruChannelMonitorV2,
    batchImage: ruBatchImage,
    misc: ruMisc
  }
}

const admins: Record<string, Modules> = {
  zh: {
    overview: zhAdminOverview,
    channels: zhAdminChannels,
    accounts: zhAdminAccounts,
    resources: zhAdminResources,
    ops: zhAdminOps,
    settings: zhAdminSettings
  },
  en: {
    overview: enAdminOverview,
    channels: enAdminChannels,
    accounts: enAdminAccounts,
    resources: enAdminResources,
    ops: enAdminOps,
    settings: enAdminSettings
  },
  ru: {
    overview: ruAdminOverview,
    channels: ruAdminChannels,
    accounts: ruAdminAccounts,
    resources: ruAdminResources,
    ops: ruAdminOps,
    settings: ruAdminSettings,
    audit: ruAdminAudit,
    promptAudit: ruAdminPromptAudit,
    plugins: ruAdminPlugins
  }
}

describe.each(Object.keys(roots))('locale %s spread assembly', (locale) => {
  it('root modules have no overlapping top-level keys', () => {
    expect(collisions(roots[locale])).toEqual([])
  })

  it('root modules do not shadow explicitly named namespaces', () => {
    for (const [name, mod] of Object.entries(roots[locale])) {
      for (const key of ['admin', 'adminAccessKeys', 'mcp']) {
        expect(Object.keys(mod), `module ${name} must not define "${key}"`).not.toContain(key)
      }
    }
  })

  it('admin modules have no overlapping top-level keys', () => {
    expect(collisions(admins[locale])).toEqual([])
  })
})
