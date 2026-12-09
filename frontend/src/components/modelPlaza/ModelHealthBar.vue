<template>
  <!--
    渠道健康行（价格上方那一条）。

    2026-11-24 主人第二轮改动（在卡片截图上画了两个红框）：
      「把两个红框中上方的显示搬到下方的红框中，展示的方式还是这种竖着的长方形。
        openai 右边不需要有东西。」
      · 上红框 = 卡片顶部 @OPENAI 徽章右边那排 5px 小方块（探测点阵）；
      · 下红框 = 这一行「● 渠道健康 98.7%」+ 它下面那根 6px 横条。
    2026-11-26 主人第三轮改动：「下方的这个检测的长方形由 16 个增加到 60 个」。
    16 → 60 之后一行放不下（实测卡片内宽约 258px，扣掉药丸与窗口只剩几十像素），
    所以这里拆成**两行**：
      第一行：状态点 + 一句人话 → 成功率药丸 → 统计窗口；
      第二行：一排**竖着的长方形色条**，占满整卡宽度（60 根 × 2px + 条间 2px ≈ 238px）。
    竖条规格（主人第一轮定的 3px，本轮为塞下 60 根收窄到 2px）：2px 宽 × 14px 高、
    rounded-[1px]、条间 2px；颜色按**每根自己的状态**
    （成功绿 emerald-500 / 降级黄 amber-500 / 失败红 red-500）。
    原来那根 6px 横条被竖条取代了（横条本来就是「成功率撑开的一段填充」的粗糙版）。
    后端本来就只回最近 60 根（plazaChannelHealthProbeLimit = 60），前端以前只画 16 根，
    等于把后端给的一半数据丢了。

    ⚠️ 数据来源（2026-11-24 主人第二轮定死，别再改回去）：
    **只画真数据**。色条唯一的数据源是 `probes` —— 后端 channel_health 里的逐次探测序列，
    取值是状态名 operational / degraded / failed / error（task-17 补的 `channel_health.probes`）。
    **没有 probes 就一根都不画**，只留一个灰虚线空框占位：
      · 后端到现在只给 state / success_rate / sample_count / checked_at / channel_name / upstream，
        **没有逐次序列**；
      · 拿样本数（sample_count）和档位去「造」一排点，看着像真探测记录 —— 那是编数据，已经删掉；
      · 宁可空着，也不许把猜出来的当成真实结果展示（dev 预览页 `/dev/monitor-style` 是另一回事：
        那一页本来就是假数据，示意色条在那儿自己造，组件本身不造）。

    为什么不做成告警横幅那样刺眼：一屏会有几十张卡，一整片红黄就看不出哪张真有问题。
    所以有两个「降噪」的做法：药丸只包住数字那一小块、不铺满整行；unknown 档一根色条都不画 ——
    没采到数据既不是「挂了」也不是「正常」。
  -->
  <div
    class="flex flex-col gap-1"
    data-testid="model-health-bar"
    :data-health="healthAttr"
    :title="tooltip"
  >
    <!--
      第一行：● + 人话（左）→ 成功率药丸 → 统计窗口（最右）。
      色条本身挪到第二行（见下面那段注释），所以这一行现在只放图文信息：
      60 根色条要占满整卡宽度，和药丸 + 窗口挤在一行里是排不下的。
    -->
    <div class="flex items-center gap-2 text-[11px] leading-none">
      <span
        class="h-1.5 w-1.5 shrink-0 rounded-full"
        :class="dotClass"
        data-testid="model-health-dot"
        aria-hidden="true"
      ></span>
      <span class="min-w-0 flex-1 truncate" :class="labelClass" data-testid="model-health-label">{{
        labelText
      }}</span>
      <!--
        成功率药丸。
        为什么连「—」也要套药丸、不让元素消失：位置固定，几十张卡扫下来眼睛才有落点，
        也不会因为少了几像素让整行错位；灰底 + 「—」一眼就能认成「没采到」。
      -->
      <span
        class="shrink-0 rounded-full px-2 py-[2px] text-[14px] font-bold leading-none tabular-nums"
        :class="[rateClass, pillClass]"
        data-testid="model-health-rate"
        >{{ rateText }}</span
      >
      <span v-if="windowLabel" class="shrink-0 text-[10px] leading-none text-gray-400 dark:text-dark-500">{{
        windowLabel
      }}</span>
    </div>
    <!--
      第二行：竖条区，**占满整卡宽度**（第一行那套图文已经收在上面）。
      三层是刻意的（三个老 data-testid 各占一层，名字一个没改）：
        · model-health-track —— 轨道/空框：没有逐次数据时就是那条灰虚线空框；
        · model-health-fill  —— 填充层：**有真数据才存在**，没有就整个不画；
        · model-probe-dots   —— 整排色条的容器（title 也跟着搬过来）。
      justify-end + overflow-hidden 一起用，是为了「多了就裁掉最旧的」：
      色条贴右排，行不够宽时从左边（最旧的一端）溢出被裁掉，最右边永远是最新那次。
    -->
    <span
      class="flex h-3.5 w-full items-center justify-end overflow-hidden rounded-[1px]"
      :class="trackClass"
      data-testid="model-health-track"
    >
      <span
        v-if="bars.length"
        class="flex h-full min-w-0 items-center justify-end"
        data-testid="model-health-fill"
      >
        <span
          class="flex h-full min-w-0 items-center gap-[2px]"
          data-testid="model-probe-dots"
          :title="dotsTitle"
        >
          <span
            v-for="(bar, index) in bars"
            :key="index"
            class="h-3.5 w-[2px] shrink-0 rounded-[1px]"
            :class="bar"
          ></span>
        </span>
      </span>
    </span>
  </div>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import type { ModelHealthState } from './types'

export type { ModelHealthState }

const props = withDefaults(
  defineProps<{
    /** 健康档位。后端给 healthy / warning / critical，没数据给 unknown */
    healthy?: ModelHealthState
    /** 窗口内成功率 0~100；null 表示没样本（显示「—」，不是 0%） */
    successRate?: number | null
    /** 左侧文案，不传就按档位取默认值 */
    label?: string
    /** 右侧统计窗口，例如「近 24 小时」；传空字符串就不显示 */
    windowLabel?: string
    /** 鼠标悬停时的补充说明（比如样本数），不传就用成功率拼一句 */
    tooltip?: string
    /**
     * 逐次探测序列（后端 task-17 补的 channel_health.probes）。
     * ✅ 取值是**状态名**：operational / degraded / failed / error（后端直用
     *    channel_monitor_histories.status）；h / w / c 只是 dev 预览页的简写，仅作兼容。
     * ⚠️ 这是**唯一**的色条数据源：不传 / 空数组 = 一根都不画，绝不用样本数去造。
     */
    probes?: string[] | null
  }>(),
  {
    healthy: 'unknown',
    successRate: null,
    label: '',
    windowLabel: '近 24 小时',
    tooltip: '',
    // probes 默认 null：null = 「上游还没给逐次序列」，界面就空着（灰虚线框）。
    // 这里不能写 undefined —— withDefaults 会把 undefined 当成「默认值是函数式写法」，类型对不上。
    probes: null
  }
)

/**
 * 四档颜色。
 *
 * 为什么不用主题里的 primary 绿：primary 是青绿色，和「本站售价」的绿色文字撞在一起，
 * 会让人分不清哪个是健康、哪个是价格。这里直接用 Tailwind 自带的 emerald，
 * 一眼就是「通行灯」的绿，和价格强调色拉开了距离。
 *
 * 灰档（unknown）刻意什么都不说：没采到数据不等于挂了，
 * 既不能标绿（骗人）也不能标红（吓人），留灰最诚实。
 *
 * 每档给三个地方上色，全都取自同一套色板（只在浓淡上分档）：
 *   dot   —— 状态小圆点
 *   pill  —— 成功率药丸的淡底
 *   rate  —— 成功率数字本身的颜色
 * 竖条**不用**这里的分档色：每根按它自己的那一次上色（见 BAR_STYLE）——
 * 一排里一根绿一根红，才是「最近几次有成功也有失败」的真实读法。
 */
interface HealthStyle {
  dot: string
  label: string
  rate: string
  pill: string
}

/** 没有任何逐次数据时的轨道：一条灰虚线空框，一根色条都不画。 */
const NO_SAMPLE_TRACK = 'border border-dashed border-gray-300 bg-transparent dark:border-dark-600'

/**
 * 有逐次数据时的轨道底：中性浅灰。
 *
 * 为什么**不**用档位淡色（绿/黄/红底）：色条是「贴右排」的（右边最新），
 * 行宽富余时左边会空出一截 —— 那截要是浅绿色，整条看着就像「只填了一半的进度条」，
 * 会被读成「成功率大概一半」。中性灰底只负责把这一排圈在一起，不表达任何成败。
 */
const DATA_TRACK = 'bg-gray-50 dark:bg-dark-700/30'

const STATE_STYLE: Record<ModelHealthState, HealthStyle> = {
  healthy: {
    dot: 'bg-emerald-500 shadow-[0_0_0_3px_rgba(16,185,129,0.12)]',
    label: 'text-gray-500 dark:text-dark-400',
    rate: 'text-emerald-700 dark:text-emerald-300',
    pill: 'bg-emerald-50 dark:bg-emerald-950/40'
  },
  warning: {
    dot: 'bg-amber-500 shadow-[0_0_0_3px_rgba(245,158,11,0.14)]',
    label: 'text-amber-600 dark:text-amber-400',
    rate: 'text-amber-600 dark:text-amber-400',
    pill: 'bg-amber-50 dark:bg-amber-950/30'
  },
  critical: {
    dot: 'bg-red-500 shadow-[0_0_0_3px_rgba(239,68,68,0.14)]',
    label: 'text-red-600 dark:text-red-400',
    rate: 'text-red-600 dark:text-red-400',
    pill: 'bg-red-50 dark:bg-red-950/30'
  },
  unknown: {
    dot: 'bg-gray-300 dark:bg-dark-600',
    label: 'text-gray-400 dark:text-dark-500',
    rate: 'text-gray-400 dark:text-dark-500',
    pill: 'bg-gray-100 dark:bg-dark-700/50'
  }
}

/** 四档的默认文案。叫「渠道健康」是为了对上主人说的「渠道健康的展示条」。 */
const DEFAULT_LABEL: Record<ModelHealthState, string> = {
  healthy: '渠道健康',
  warning: '渠道波动',
  critical: '渠道异常',
  unknown: '暂无采样'
}

/**
 * 一根色条的颜色 = 它自己那一次的成败，和整行的档位色无关。
 * 绿/黄/红直接用 Tailwind 的 500 档：3px 宽的细条上，再淡就看不见了。
 * 灰档是「这一次的结果我们读不懂」（后端新加的状态 / 空值），不是失败、也不是成功。
 */
const BAR_STYLE = {
  ok: 'bg-emerald-500',
  warn: 'bg-amber-500',
  fail: 'bg-red-500',
  unknown: 'bg-gray-300'
} as const

/**
 * 一排最多画这么多根。
 *
 * 2026-11-26 主人要求「检测的长方形由 16 个增加到 60 个」：60 跟后端对齐 ——
 * plazaChannelHealthProbeLimit 就是 60（backend/internal/service/model_plaza_channel_health.go），
 * 后端早就给了 60 根，前端以前只画后 16 根，等于把一半历史丢掉。
 * 上限仍然是 60：多出来的先裁最旧的，保证 60 根 × (2px + 2px 间距) 刚好铺满一张卡。
 */
const BAR_LIMIT = 60

// 兜底成 unknown：后端哪天多返回一个以前没见过的档位，也不应该让整张卡变灰掉。
const state = computed<ModelHealthState>(() =>
  props.healthy in STATE_STYLE ? props.healthy : 'unknown'
)

const style = computed(() => STATE_STYLE[state.value])
const dotClass = computed(() => style.value.dot)
const labelClass = computed(() => style.value.label)
const rateClass = computed(() => style.value.rate)
const pillClass = computed(() => style.value.pill)

const labelText = computed(() => props.label || DEFAULT_LABEL[state.value])

/**
 * 成功率文案。
 *
 * 拿不到数字（null / undefined / NaN）时一律写「—」，绝不留空、更不写「0.0%」：
 * 0% 会被读成「这家渠道全挂了」，而实际只是我们还没采到数据，两件事差别很大；
 * 留空则会让药丸变成一个空壳子，看着像界面坏了。
 */
const rateText = computed(() => {
  const rate = props.successRate
  if (rate === null || rate === undefined || Number.isNaN(rate)) return '—'
  return `${rate.toFixed(1)}%`
})

/**
 * 这一次探测是什么结果 → 画什么颜色。
 *
 * ✅ **主契约是状态名**（后端 task-17 直接取 channel_monitor_histories.status）：
 *      operational → 绿 / degraded → 黄 / failed、error → 红。
 * `h` / `w` / `c` 继续兼容，但**只是 dev 预览页的简写**（/dev/monitor-style 的假数据），
 * 不是后端契约 —— 以后写新代码请用状态名。
 *
 * 其余任何值（后端以后新加的状态、空串、null）→ **一根中性灰条**：
 *   灰 = 「这一次的结果读不懂」，既不能猜成绿（编数据），也不能算红（吓人）；
 *   而且**只让这一根变灰**，整排照常画 —— 后端加个新状态不该让整排色条消失。
 */
function barClassOf(code: string): string {
  switch (code) {
    case 'operational':
    case 'h':
      return BAR_STYLE.ok
    case 'degraded':
    case 'w':
      return BAR_STYLE.warn
    case 'failed':
    case 'error':
    case 'c':
      return BAR_STYLE.fail
    default:
      return BAR_STYLE.unknown
  }
}

/**
 * 这一排色条画哪几根、什么颜色 —— **只来自 `probes`（真实逐次序列）**。
 *
 * 四条规矩：
 *   1. unknown（没样本）一根都不画 —— 哪怕上游误给了一串序列也不画：
 *      没有样本的渠道摆一排绿点，是最容易被读错的一种「好看」；
 *   2. 没有 `probes`（后端还没上 task-17，或这条渠道确实没采到）→ 空数组 → 一根都不画；
 *   3. **每一根都画**：认得的值上绿/黄/红，认不出的（新状态、空串、null）画中性灰 ——
 *      只有整排一根都没有才算「没数据」，一个值读不懂绝不让整排消失；
 *   4. 最左边最旧、最右边最新：超出 BAR_LIMIT（60）时**从前面（最旧）裁**，保留最近的那一段。
 */
const bars = computed<string[]>(() => {
  if (state.value === 'unknown') return []
  const codes = props.probes
  if (!codes || !codes.length) return []
  return codes.map((code) => barClassOf(code)).slice(-BAR_LIMIT)
})

/**
 * 色条的悬停说明。
 * 老文案是「最近 N 次探测」——现在没有任何编造的成分了，直接写明它是逐次结果。
 */
const dotsTitle = computed(
  () => `最近 ${bars.value.length} 次逐次探测（最左最旧、最右最新）`
)

/**
 * 轨道颜色：有逐次数据时是中性浅灰底，**没有就一律灰虚线空框** ——
 * 没有数据却铺一条绿底，会被读成「这段时间样本都是好的」。
 */
const trackClass = computed(() => (bars.value.length ? DATA_TRACK : NO_SAMPLE_TRACK))

// 直接写进 DOM 属性，方便测试和自动化按档位查元素；写普通字符串字面量是必须的 ——
// 模板里写 :data-health="state"，Vue 编译器会把裸标识符当成组件 props 名来校验，直接编译失败。
const healthAttr = computed(() => state.value as string)

const tooltip = computed(() => {
  if (props.tooltip) return props.tooltip
  if (state.value === 'unknown') return '还没有采集到这个模型的探测数据'
  // 窗口文案要跟右边显示的那个一致：广场页的数据是近 7 天，硬写「近 24 小时」就是错的标签。
  return `${props.windowLabel || '近 24 小时'}探测成功率 ${rateText.value}`
})
</script>
