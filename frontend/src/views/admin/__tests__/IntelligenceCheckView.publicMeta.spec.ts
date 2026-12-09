import { defineComponent, h } from 'vue'

import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, afterEach, describe, expect, it, vi } from 'vitest'

import IntelligenceCheckView from '@/views/admin/IntelligenceCheckView.vue'
import zhIntelligenceCheck from '@/i18n/locales/zh/admin/intelligenceCheck'

// 用户端（非管理员）智力检测页的渲染契约：卡片第二行必须显示「模型 · 智力等级」——
// 这是用户唯一能看出「这张卡跑的是什么模型、用了什么智力等级」的线索；
// 同时账号 id / 账号名 / 上游标识一个都不许出现。
// 这里用真实中文文案渲染：键写错会直接回显成 key 原文，断言立刻失败，不会静默通过。

const { listPublicRuns, getPublicArtifact, listAccounts, listRuns, getArtifact } = vi.hoisted(() => ({
  listPublicRuns: vi.fn(),
  getPublicArtifact: vi.fn(),
  listAccounts: vi.fn(),
  listRuns: vi.fn(),
  // 管理端取作品原文（源码 / 下载用的就是它）必须在用例里可断言，所以提到 hoisted。
  getArtifact: vi.fn()
}))

// 同一页面服务两种身份，身份开关要能在用例间切换（vi.mock 工厂提升，所以放 hoisted 里）。
const authState = vi.hoisted(() => ({ isAdmin: false }))

// vi.mock 的工厂会被提升到文件顶部，里面既不能引用顶层 import，也不能动态 import
// （两者都会变成「Cannot access '__vi_import_N__' before initialization」）。
// 所以用一个 vi.hoisted 出来的桥接对象持有真实文案，等 import 初始化后再注入。
const i18nBridge = vi.hoisted(() => ({ messages: undefined as unknown }))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: { list: listAccounts },
    intelligenceCheck: {
      listRuns,
      createRun: vi.fn(),
      reviewRun: vi.fn(),
      getArtifact
    }
  }
}))

vi.mock('@/api/intelligenceCheckPublic', () => ({
  intelligenceCheckPublicAPI: { listPublicRuns, getPublicArtifact }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() })
}))

// 身份可在用例间切换：默认普通用户（页面只允许调用脱敏公开接口），管理端用例再打开。
vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    get isAdmin() {
      return authState.isAdmin
    }
  })
}))

// 布局/弹窗/图标一律用渲染函数桩件（不走运行时模板编译，也不受 vi.mock 提升影响）。
const AppLayoutStub = defineComponent({
  name: 'AppLayout',
  setup: (_props, { slots }) => () => h('main', slots.default?.())
})

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  setup: (_props, { slots }) => () => h('div', slots.default?.())
})

const IconStub = defineComponent({
  name: 'Icon',
  props: { name: { type: String, required: false } },
  setup: () => () => h('i')
})

vi.mock('vue-i18n', async (importOriginal) => {
  // 只替换 useI18n；createI18n 等真实导出必须保留 —— src/i18n/index.ts 在模块加载时
  // 就要用 createI18n 建实例，缺了它会直接 "No createI18n export is defined on the mock"。
  const actual = await importOriginal<typeof import('vue-i18n')>()

  type Messages = { [key: string]: string | Messages }

  // 与真实 locale 同路径取值 + 极简 {占位符} 替换，够这个页面用。
  const translate = (key: string, params?: Record<string, unknown>) => {
    let node: string | Messages | undefined = i18nBridge.messages as Messages | undefined
    for (const part of key.replace(/^admin\./, '').split('.')) {
      node = typeof node === 'string' ? undefined : node?.[part]
    }
    if (typeof node !== 'string') return key
    if (!params) return node
    return Object.entries(params).reduce(
      (text, [name, value]) => text.replaceAll(`{${name}}`, String(value)),
      node
    )
  }

  return { ...actual, useI18n: () => ({ t: translate }) }
})

// 注入真实中文文案：此时顶层 import 已初始化，键写错会回显成 key 原文，断言立刻失败。
// 注意这里注入的是整个模块（含 intelligenceCheck 这一层），与 translate 里「剥掉 admin. 前缀」
// 的取值方式对齐；少这一层就会一路取不到值、静默退化成回显 key。
i18nBridge.messages = zhIntelligenceCheck

// 管理端现在是「最近 7 天」时间轴：测试用的 run 必须落在这 7 天里，
// 否则会被窗口过滤掉，页面上根本看不到卡片。用「现在」生成，不写死日期。
const recentIso = (daysAgo = 0) => {
  const date = new Date()
  date.setDate(date.getDate() - daysAgo)
  return date.toISOString()
}

// 一条公开卡片：模型与等级必须露出来；account_id / 账号名 / 上游标识后端根本不会给。
// created_at 必须落在 7 天窗口里 —— 2026-12-01 起用户端也按天展示，
// 窗口外的记录不上墙（否则就是「拿别的日子的结果凑数」）。
const publicCard = {
  id: 11,
  index: 1,
  status: 'completed',
  verdict: 'unknown',
  latency_ms: 242100,
  has_artifact: true,
  artifact_url: '/api/v1/intelligence-check/runs/11/artifact',
  created_at: recentIso(0),
  model_id: 'glm-5.3-flashx',
  reasoning_effort: 'xhigh'
}

async function mountView() {
  const wrapper = mount(IntelligenceCheckView, {
    global: {
      stubs: {
        AppLayout: AppLayoutStub,
        BaseDialog: BaseDialogStub,
        Icon: IconStub
      }
    }
  })
  await flushPromises()
  return wrapper
}

async function mountWall(items: unknown[]) {
  listPublicRuns.mockResolvedValue({ items, total: items.length })
  return mountView()
}

describe('用户端智力检测作品墙', () => {
  beforeEach(() => {
    authState.isAdmin = false
    listPublicRuns.mockReset()
    getPublicArtifact.mockReset()
    getPublicArtifact.mockResolvedValue('')
    getArtifact.mockReset()
  })

  it('卡片第二行显示模型名与智力等级', async () => {
    const wrapper = await mountWall([publicCard])
    const text = wrapper.text()

    expect(text).toContain('账号 1')
    expect(text).toContain('glm-5.3-flashx')
    expect(text).toContain('智力等级 xhigh')
    // 文案真实存在（不是回显的 key 原文），且不带管理员那行的 #账号id 前缀。
    expect(text).not.toContain('admin.intelligenceCheck')
    expect(text).not.toContain('#')

    wrapper.unmount()
  })

  it('记录里没有模型信息时整行不渲染，也不编造「未记录模型」', async () => {
    const wrapper = await mountWall([
      { ...publicCard, model_id: undefined, reasoning_effort: undefined }
    ])
    const text = wrapper.text()

    expect(text).toContain('账号 1')
    expect(text).not.toContain('智力等级')
    expect(text).not.toContain('未记录模型')

    wrapper.unmount()
  })

  it('只有模型、没有智力等级时只显示模型名', async () => {
    const wrapper = await mountWall([{ ...publicCard, reasoning_effort: undefined }])
    const text = wrapper.text()

    expect(text).toContain('glm-5.3-flashx')
    expect(text).not.toContain('智力等级')

    wrapper.unmount()
  })

  // 公开接口不下发字节数：卡片上就不该出现这一行（不许编一个 0 出来）。
  it('公开卡片没有字节数数据时整行不渲染', async () => {
    const wrapper = await mountWall([publicCard])

    expect(wrapper.find('[data-testid="intelligence-check-bytes"]').exists()).toBe(false)

    wrapper.unmount()
  })

  // 2026-12-01 主人要求：用户端也按天展示，且每格只放那天**真实产生**的结果。
  // 窗口外的旧记录不许冒名顶替出现在任何一格。
  it('窗口外的旧记录不上墙，今天的记录落在今天那一格', async () => {
    const wrapper = await mountWall([
      publicCard,
      { ...publicCard, id: 12, index: 2, artifact_url: '/api/v1/intelligence-check/runs/12/artifact', created_at: '2026-10-01T09:00:00Z' }
    ])

    const rows = wrapper.findAll('[data-testid="intelligence-check-timeline-day"]')
    expect(rows.length).toBe(7)
    // 第一格（今天）只有今天那条；旧记录在任何一格都不出现。
    expect(rows[0].findAll('article')).toHaveLength(1)
    expect(wrapper.findAll('[data-run-id="12"]')).toHaveLength(0)

    wrapper.unmount()
  })

  // 用户端同样必须是「一条时间轴」：左列日期、右侧当天的结果，而不是一堆混在一起的卡。
  it('用户端渲染 7 天时间轴，日期刻度齐全', async () => {
    const wrapper = await mountWall([publicCard])

    const rows = wrapper.findAll('[data-testid="intelligence-check-timeline-day"]')
    expect(rows).toHaveLength(7)
    expect(rows[0].text()).toContain('今天')

    wrapper.unmount()
  })

  // 「查看源码 / 下载」是管理端新增的能力：这一页同时服务普通用户，弹窗也是共用的，
  // 所以必须证明普通用户侧的弹窗与改动前一致 —— 没有任何源码入口。
  it('普通用户的预览弹窗里没有源码 / 复制 / 下载入口', async () => {
    const wrapper = await mountWall([publicCard])
    await wrapper.find('article button').trigger('click')
    await flushPromises()

    expect(wrapper.find('iframe[sandbox="allow-scripts"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="intelligence-check-tab-source"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="intelligence-check-copy"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="intelligence-check-download"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="intelligence-check-source"]').exists()).toBe(false)

    wrapper.unmount()
  })
})

// 同一个 .vue 文件服务两种身份：改用户端那一行，必须证明管理端那行没被带坏。
describe('管理端智力检测作品墙（回归护栏）', () => {
  const adminAccount = {
    id: 37,
    name: 'openai-账号1',
    extra: { intelligence_check_enabled: true }
  }
  const adminRun = {
    id: 11,
    account_id: 37,
    status: 'completed',
    verdict: 'unknown',
    model_id: 'glm-5.3-flashx',
    reasoning_effort: 'xhigh',
    has_html: true,
    latency_ms: 242100,
    // 时间轴只展示 7 天窗口内的记录：这里必须给「今天」，否则卡片不会上墙。
    created_at: recentIso(0),
    reviewed_at: null
  }

  beforeEach(() => {
    authState.isAdmin = true
    listAccounts.mockReset()
    listRuns.mockReset()
    getArtifact.mockReset()
    listAccounts.mockResolvedValue({ items: [adminAccount], total: 1, page: 1, page_size: 200, pages: 1 })
    listRuns.mockResolvedValue({ items: [adminRun], total: 1, page: 1, page_size: 20, pages: 1 })
  })

  afterEach(() => {
    authState.isAdmin = false
  })

  it('仍是「#账号id · 模型 · 智力等级」，且显示账号名而不是「账号 N」', async () => {
    const wrapper = await mountView()
    const text = wrapper.text()

    expect(text).toContain('#37 · glm-5.3-flashx · xhigh')
    expect(text).toContain('openai-账号1')
    // 管理端不走公开的「账号 N」匿名标签，也不该出现用户端那套文案键。
    expect(text).not.toContain('账号 1')
    expect(text).not.toContain('admin.intelligenceCheck')

    wrapper.unmount()
  })
})

// 「拿到那一串代码」：管理端必须能把作品原文当纯文本看到、复制走、下载成 .html。
// 这里锁三件事：
//   1) 切到源码看到的字符与接口原文逐字相同 —— 且原文里的标签被转义成字符，没有变成真元素；
//   2) 点「下载 .html」产生的 Blob 内容等于原文本身（不改写、不加壳）；
//   3) 文件名按 intelligence-check-<runID>-<model>.html 拼。
describe('管理端智力检测：查看源码与下载 .html', () => {
  // 故意带上 < > & 和 script 标签：既验证转义（不执行、不成元素），也验证下载内容逐字一致。
  const artifactHtml = [
    '<!DOCTYPE html>',
    '<html lang="zh-CN"><head><meta charset="utf-8"><title>pelican &amp; bicycle</title>',
    '<style>@keyframes ride { from { left: 0 } to { left: 100% } }</style></head>',
    '<body><svg viewBox="0 0 10 10"><circle cx="1" cy="1" r="1" /></svg>',
    '<script>window.__executed = true</script>',
    '</body></html>'
  ].join('\n')

  const account = {
    id: 37,
    name: 'openai-账号1',
    extra: { intelligence_check_enabled: true }
  }
  const run = {
    id: 11,
    account_id: 37,
    status: 'completed',
    verdict: 'unknown',
    model_id: 'glm-5.3-flashx',
    reasoning_effort: 'xhigh',
    has_html: true,
    // 这是「库里那条记录的字节数」：卡片与弹窗都必须照它显示，不许自己换算。
    html_bytes: artifactHtml.length,
    latency_ms: 242100,
    // 同前：管理端只渲染 7 天窗口内的记录。
    created_at: recentIso(0),
    reviewed_at: null
  }

  // jsdom 的 Blob 没有 .text()，用 FileReader 读回内容（node/jsdom 都实现了它）。
  const readBlobText = (blob: Blob) =>
    new Promise<string>((resolve, reject) => {
      const reader = new FileReader()
      reader.onload = () => resolve(String(reader.result))
      reader.onerror = () => reject(reader.error)
      reader.readAsText(blob)
    })

  // jsdom 没实现 createObjectURL，下载链路只能自己装一套，才能看住「到底下载了什么」。
  const createObjectURL = vi.fn(() => 'blob:test')
  const revokeObjectURL = vi.fn()
  let downloadedName = ''
  const clickSpy = vi
    .spyOn(HTMLAnchorElement.prototype, 'click')
    .mockImplementation(function (this: HTMLAnchorElement) {
      downloadedName = this.download
    })

  beforeEach(() => {
    authState.isAdmin = true
    listAccounts.mockReset()
    listRuns.mockReset()
    getArtifact.mockReset()
    createObjectURL.mockClear()
    revokeObjectURL.mockClear()
    downloadedName = ''
    Object.defineProperty(URL, 'createObjectURL', {
      configurable: true,
      writable: true,
      value: createObjectURL
    })
    Object.defineProperty(URL, 'revokeObjectURL', {
      configurable: true,
      writable: true,
      value: revokeObjectURL
    })
    listAccounts.mockResolvedValue({ items: [account], total: 1, page: 1, page_size: 200, pages: 1 })
    listRuns.mockResolvedValue({ items: [run], total: 1, page: 1, page_size: 20, pages: 1 })
    getArtifact.mockResolvedValue(artifactHtml)
  })

  afterEach(() => {
    authState.isAdmin = false
    clickSpy.mockClear()
  })

  async function openDialog() {
    const wrapper = await mountView()
    // 卡片上的大图按钮就是打开弹窗的入口。
    await wrapper.find('article button').trigger('click')
    await flushPromises()
    return wrapper
  }

  it('切到源码后看到的字符与接口原文逐字相同，且没有被当成元素渲染', async () => {
    const wrapper = await mountView()
    // 还没打开弹窗：没有源码块。
    expect(wrapper.find('[data-testid="intelligence-check-source"]').exists()).toBe(false)
    wrapper.unmount()

    const opened = await openDialog()
    // 默认是预览：源码块不在，沙箱 iframe 在。
    expect(opened.find('[data-testid="intelligence-check-source"]').exists()).toBe(false)
    expect(opened.find('iframe[sandbox="allow-scripts"]').exists()).toBe(true)

    await opened.find('[data-testid="intelligence-check-tab-source"]').trigger('click')

    const source = opened.find('[data-testid="intelligence-check-source"]')
    expect(source.exists()).toBe(true)
    // 逐字一致：既不是渲染结果，也没有被截断。
    expect(source.text()).toBe(artifactHtml)
    // 关键安全断言：原文里的标签是「字符」，页面上没有生成 svg / script 元素。
    expect(source.html()).toContain('&lt;!DOCTYPE html&gt;')
    expect(source.find('svg').exists()).toBe(false)
    expect(source.find('script').exists()).toBe(false)

    // 还能切回预览。
    await opened.find('[data-testid="intelligence-check-tab-preview"]').trigger('click')
    expect(opened.find('[data-testid="intelligence-check-source"]').exists()).toBe(false)
    expect(opened.find('iframe[sandbox="allow-scripts"]').exists()).toBe(true)

    opened.unmount()
  })

  it('下载出来的 Blob 内容等于作品原文，文件名带 run id 与模型名', async () => {
    const wrapper = await openDialog()

    // 预览模式下也能直接下载（下载按钮不依赖当前是哪个 tab）。
    await wrapper.find('[data-testid="intelligence-check-download"]').trigger('click')

    expect(createObjectURL).toHaveBeenCalledTimes(1)
    const blob = createObjectURL.mock.calls[0][0] as Blob
    expect(blob.type).toBe('text/html;charset=utf-8')
    // 本用例的核心：下载内容与接口原文逐字一致。
    await expect(readBlobText(blob)).resolves.toBe(artifactHtml)
    expect(downloadedName).toBe('intelligence-check-11-glm-5.3-flashx.html')

    wrapper.unmount()
  })

  it('卡片上显示代码字节数，与记录里的 html_bytes 一致', async () => {
    const wrapper = await mountView()
    const bytes = wrapper.find('[data-testid="intelligence-check-bytes"]')

    expect(bytes.exists()).toBe(true)
    expect(bytes.text()).toBe(`代码 ${artifactHtml.length} 字节`)

    wrapper.unmount()
  })
})
