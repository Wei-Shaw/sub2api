<template>
  <AppLayout>
    <div class="space-y-6">
      <!-- 标题与说明已由页面顶部承载，这里不再重复渲染同一份文案，只保留操作按钮。 -->
      <div class="flex flex-wrap items-center justify-end gap-4">
        <div class="flex items-center gap-2">
          <button type="button" class="btn btn-secondary btn-sm" :disabled="loading" @click="load()">
            <Icon name="refresh" size="sm" :class="loading ? 'animate-spin' : ''" />
            <span>{{ t('admin.intelligenceCheck.refresh') }}</span>
          </button>
          <button
            v-if="isAdmin"
            type="button"
            class="btn btn-primary btn-sm"
            :disabled="batchRunning || !runnableCount"
            @click="runAll"
          >
            <span>{{ batchRunning ? t('admin.intelligenceCheck.running') : t('admin.intelligenceCheck.runAll') }}</span>
          </button>
        </div>
      </div>

      <p
        v-if="notice"
        class="rounded-lg border border-emerald-200 bg-emerald-50 px-3 py-2 text-xs text-emerald-800 dark:border-emerald-800/50 dark:bg-emerald-900/20 dark:text-emerald-200"
        data-testid="intelligence-check-notice"
      >
        {{ notice }}
      </p>

      <!-- 一条 7 天竖线时间轴，管理员与普通用户**共用同一份布局**（2026-12-01 主人要求）：
           左列时间、中间竖线+每天一个圆点、右侧**那一天真实产生的**跑测结果。
           某天没有记录就空着，绝不拿别的日子的结果去填这一格。
           两种身份只差卡片内容（管理员看账号真身、普通用户看脱敏序号）与操作按钮，
           按钮另受「只有当天（今天）才有」的限制。 -->
      <div class="flex flex-col">
        <!-- 这条提示面向管理员（引导去「账号管理」开开关），普通用户侧不显示。
             只看「有没有启用账号」，不看「有没有跑测记录」：没有记录时时间轴照样要画出 7 天刻度。 -->
        <p
          v-if="isAdmin && !loading && !enabledAccounts.length"
          class="mb-4 rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800 dark:border-amber-800/50 dark:bg-amber-900/20 dark:text-amber-200"
        >
          {{ t('admin.intelligenceCheck.noEnabledAccounts') }}
        </p>
        <div
          v-else-if="isAdmin && loading && !accounts.length"
          class="flex h-40 items-center justify-center text-gray-400"
        >
          <Icon name="refresh" size="md" class="animate-spin" />
        </div>
        <!-- 普通用户侧的加载中与空态。管理员的「一条记录都没有」由上面的引导条 + 7 天空刻度承担，
             不进这个分支，免得把时间轴换成一句空文案。 -->
        <div
          v-else-if="!isAdmin && loading && !cards.length"
          class="flex h-40 items-center justify-center text-gray-400"
        >
          <Icon name="refresh" size="md" class="animate-spin" />
        </div>
        <div
          v-else-if="!isAdmin && !cards.length"
          class="rounded-xl border border-dashed border-gray-300 p-10 text-center text-sm text-gray-500 dark:border-dark-600 dark:text-gray-400"
        >
          {{ t('admin.intelligenceCheck.card.untestedHint') }}
        </div>
        <div v-else data-testid="intelligence-check-timeline">
          <div
            v-for="day in timelineDays"
            :key="day.key"
            data-testid="intelligence-check-timeline-day"
            class="relative flex gap-3 sm:gap-4"
          >
            <!-- 左列：时间。固定宽度 + 右对齐，让日期像刻度一样贴着竖线。 -->
            <div class="w-20 shrink-0 pt-1 text-right sm:w-24">
              <p
                data-testid="intelligence-check-day-date"
                class="text-sm font-medium tabular-nums text-gray-700 dark:text-gray-200"
              >
                {{ day.dateLabel }}
              </p>
              <p
                class="mt-0.5 text-xs"
                :class="day.isToday
                  ? 'font-medium text-sky-600 dark:text-sky-400'
                  : 'text-gray-400 dark:text-gray-500'"
              >
                {{ day.isToday ? t('admin.intelligenceCheck.timeline.today') : day.weekdayLabel }}
              </p>
            </div>

            <!-- 中间：竖线 + 每天一个圆点。竖线按行铺满，相邻两行首尾相接成一整根；
                 今天的圆点用强调色实心，其余用浅色，一眼能定位到「今天」。 -->
            <div class="relative flex w-4 shrink-0 justify-center" aria-hidden="true">
              <span class="absolute inset-y-0 left-1/2 w-px -translate-x-1/2 bg-gray-200 dark:bg-dark-600"></span>
              <span
                class="relative mt-1.5 h-2.5 w-2.5 rounded-full ring-4"
                :class="day.isToday
                  ? 'bg-sky-500 ring-sky-100 dark:bg-sky-400 dark:ring-sky-900/40'
                  : 'bg-gray-300 ring-white dark:bg-dark-500 dark:ring-dark-800'"
              ></span>
            </div>

            <!-- 右列：该天的结果。多张卡用 grid 横向排、自动换行，不把卡片压扁成一竖条；
                 底部留 pb-6 是给下一天的行距，竖线靠这层内边距自然接上。 -->
            <div class="min-w-0 flex-1 pb-6">
              <div
                v-if="day.cards.length"
                class="grid gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 2xl:grid-cols-5"
              >
                <article
                  v-for="card in day.cards"
                  :key="card.runId"
                  :data-run-id="card.runId"
                  class="flex flex-col overflow-hidden rounded-xl border border-gray-200 bg-white shadow-sm transition hover:shadow-md dark:border-dark-600 dark:bg-dark-800"
                >
                  <header class="flex items-start justify-between gap-3 px-4 py-3">
                    <div class="min-w-0">
                      <p class="truncate text-sm font-semibold text-gray-900 dark:text-white">
                        {{ card.displayName }}
                      </p>
                      <!-- 卡片压小之后（2026-11-26）这一行放不下会被截成「#40 · gpt-6.2-astra · x…」，
                           所以时间轴里的 meta 行改成换行显示，别把模型/等级吃掉。 -->
                      <p
                        v-if="card.metaLine"
                        class="mt-0.5 break-words text-xs leading-4 text-gray-500 dark:text-gray-400"
                      >
                        {{ card.metaLine }}
                      </p>
                    </div>
                    <span
                      class="whitespace-nowrap rounded-full px-2 py-0.5 text-xs font-medium"
                      :class="card.badgeClass"
                    >
                      {{ card.badgeLabel }}
                    </span>
                  </header>

                  <!-- 作品框占比（2026-11-26 主人：「展示的框的占比可以小一点」）：
                       时间轴上一屏要铺一整天的结果，4:3 太占高度，压成 16:9 再把列数加上去，
                       一天 8 条也能在一屏里看完。 -->
                  <button
                    type="button"
                    class="block aspect-video w-full overflow-hidden border-y border-gray-100 bg-gray-50 dark:border-dark-700 dark:bg-dark-900"
                    :class="card.hasArtifact && !card.inProgress ? 'cursor-zoom-in' : 'cursor-default'"
                    :disabled="!card.hasArtifact || card.inProgress"
                    :aria-label="card.displayName"
                    @click="openPreview(card)"
                  >
                    <span
                      v-if="card.inProgress"
                      class="flex h-full flex-col items-center justify-center gap-3 text-xs text-gray-500 dark:text-gray-400"
                    >
                      <span class="relative inline-flex h-14 w-14 items-center justify-center">
                        <svg
                          class="h-14 w-14 animate-spin text-gray-200 dark:text-dark-600"
                          viewBox="0 0 24 24"
                          fill="none"
                          aria-hidden="true"
                        >
                          <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="3" />
                          <path class="opacity-75" fill="currentColor" d="M12 4a8 8 0 0 0-8 8h4a4 4 0 0 1 4-4V4z" />
                        </svg>
                        <span class="absolute text-[11px] font-medium tabular-nums">{{ card.elapsedLabel }}</span>
                      </span>
                      <span>{{ card.emptyLabel }}</span>
                    </span>
                    <!--
                      缩略图的沙箱必须和大图（弹窗）用同一套策略：`allow-scripts`。
                      2026-12-11 主人：「有的画面显示不对，点进去才是真的」——
                      原因是卡片这边 sandbox="" 把脚本禁了，而模型生成的作品常常是
                      JS 跑起来之后才画出图形（canvas / 后插入 SVG），于是小框里只剩下
                      页面自带的调试面板或空白，大图里却是完整作品。
                      srcdoc + allow-scripts（不加 allow-same-origin）仍然是隔离环境：
                      脚本拿不到父页面，也读不到本站 cookie/localStorage。
                    -->
                    <iframe
                      v-else-if="card.thumbnailHtml"
                      :srcdoc="card.thumbnailHtml"
                      sandbox="allow-scripts"
                      class="pointer-events-none h-full w-full"
                      tabindex="-1"
                      :title="card.displayName"
                    />
                    <span
                      v-else
                      class="flex h-full flex-col items-center justify-center gap-2 px-4 text-center text-xs text-gray-400"
                    >
                      <Icon
                        v-if="card.pending"
                        name="refresh"
                        size="md"
                        class="animate-spin text-gray-300 dark:text-dark-500"
                      />
                      <span>{{ card.emptyLabel }}</span>
                    </span>
                  </button>

                  <footer class="mt-auto space-y-2 px-4 py-3">
                    <div class="space-y-0.5">
                      <p class="truncate text-xs text-gray-500 dark:text-gray-400">{{ card.detailLine }}</p>
                      <p v-if="card.reviewNote" class="truncate text-xs" :class="card.reviewNoteClass">
                        {{ card.reviewNote }}
                      </p>
                      <!--
                        失败原因（2026-12-12）：以前「执行失败」背后是什么只有去库里翻。
                        一行摘要 + 悬停全文；成功的卡没有这一行。
                      -->
                      <p
                        v-if="card.errorText"
                        data-testid="intelligence-check-error"
                        class="break-words text-xs leading-4 text-rose-600 dark:text-rose-400"
                        :title="card.errorTitle"
                      >
                        {{ card.errorText }}
                      </p>
                      <p
                        v-if="card.byteLabel"
                        data-testid="intelligence-check-bytes"
                        class="truncate text-xs text-gray-500 dark:text-gray-400"
                      >
                        {{ card.byteLabel }}
                      </p>
                    </div>
                    <div v-if="isAdmin && card.isToday" class="flex flex-wrap items-center justify-end gap-2">
                      <template v-if="card.canReview">
                        <button
                          type="button"
                          class="btn btn-sm shrink-0"
                          :class="card.verdict === 'pass' ? 'btn-success' : 'btn-secondary'"
                          :aria-pressed="card.verdict === 'pass'"
                          :disabled="card.reviewing"
                          @click="review(card, 'pass')"
                        >
                          <Icon name="check" size="sm" />
                          <span>{{ t('admin.intelligenceCheck.card.approve') }}</span>
                        </button>
                        <button
                          type="button"
                          class="btn btn-sm shrink-0"
                          :class="card.verdict === 'fail' ? 'btn-danger' : 'btn-secondary'"
                          :aria-pressed="card.verdict === 'fail'"
                          :disabled="card.reviewing"
                          @click="review(card, 'fail')"
                        >
                          <Icon name="x" size="sm" />
                          <span>{{ t('admin.intelligenceCheck.card.reject') }}</span>
                        </button>
                      </template>
                      <button
                        type="button"
                        class="btn btn-secondary btn-sm shrink-0"
                        :disabled="card.inProgress || card.reviewing"
                        @click="runOne(card)"
                      >
                        {{ card.inProgress ? t('admin.intelligenceCheck.running') : t('admin.intelligenceCheck.rerun') }}
                      </button>
                    </div>
                  </footer>
                </article>
              </div>
              <!-- 没跑测的那天给一行浅灰说明，而不是把这一行整条抽掉：
                   主人要看的正是「哪几天有、哪几天没有」。 -->
              <p
                v-else
                data-testid="intelligence-check-day-empty"
                class="rounded-lg border border-dashed border-gray-200 px-3 py-2 text-xs text-gray-400 dark:border-dark-600 dark:text-gray-500"
              >
                {{ t('admin.intelligenceCheck.timeline.emptyDay') }}
              </p>
            </div>
          </div>
        </div>
      </div>


      <BaseDialog :show="preview.show" :title="preview.title" width="full" @close="closePreview">
        <div class="space-y-3">
          <!-- 「看代码」是管理端的能力：这一页同时服务普通登录用户（脱敏作品墙），
               所以整块工具栏按 isAdmin 收口 —— 普通用户侧的行为与改动前逐字一致（只有预览）。
               同一份作品两种看法：预览是把它渲染出来（sandbox 隔离），源码是把原文原样摆出来。
               下载与复制只对「代码」有意义，所以跟字节数一起靠右放，切换按钮靠左。 -->
          <div v-if="isAdmin" class="flex flex-wrap items-center justify-between gap-2">
            <div
              class="inline-flex overflow-hidden rounded-lg border border-gray-200 dark:border-dark-600"
              role="tablist"
            >
              <button
                type="button"
                role="tab"
                data-testid="intelligence-check-tab-preview"
                class="px-3 py-1.5 text-xs font-medium transition"
                :class="previewMode === 'preview'
                  ? 'bg-sky-50 text-sky-700 dark:bg-sky-900/30 dark:text-sky-300'
                  : 'bg-white text-gray-500 hover:text-gray-700 dark:bg-dark-800 dark:text-gray-400'"
                :aria-selected="previewMode === 'preview'"
                @click="previewMode = 'preview'"
              >
                {{ t('admin.intelligenceCheck.source.tabPreview') }}
              </button>
              <button
                type="button"
                role="tab"
                data-testid="intelligence-check-tab-source"
                class="border-l border-gray-200 px-3 py-1.5 text-xs font-medium transition dark:border-dark-600"
                :class="previewMode === 'source'
                  ? 'bg-sky-50 text-sky-700 dark:bg-sky-900/30 dark:text-sky-300'
                  : 'bg-white text-gray-500 hover:text-gray-700 dark:bg-dark-800 dark:text-gray-400'"
                :aria-selected="previewMode === 'source'"
                @click="previewMode = 'source'"
              >
                {{ t('admin.intelligenceCheck.source.tabSource') }}
              </button>
            </div>
            <div class="flex flex-wrap items-center gap-2">
              <span
                v-if="preview.byteLabel"
                data-testid="intelligence-check-source-bytes"
                class="text-xs text-gray-500 dark:text-gray-400"
              >
                {{ preview.byteLabel }}
              </span>
              <button
                type="button"
                class="btn btn-secondary btn-sm"
                data-testid="intelligence-check-copy"
                :disabled="!preview.html"
                @click="copySource"
              >
                {{ t('admin.intelligenceCheck.source.copy') }}
              </button>
              <button
                type="button"
                class="btn btn-primary btn-sm"
                data-testid="intelligence-check-download"
                :disabled="!preview.html"
                @click="downloadSource"
              >
                {{ t('admin.intelligenceCheck.source.download') }}
              </button>
            </div>
          </div>

          <p
            v-if="previewMode === 'preview'"
            class="rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800 dark:border-amber-800/50 dark:bg-amber-900/20 dark:text-amber-200"
          >
            {{ t('admin.intelligenceCheck.previewNotice') }}
          </p>
          <!-- 源码是把模型输出当「文本」看：这里只用普通插值输出，
               绝不能改成 v-html —— 那会让不可信的作品在管理端页面里直接执行。 -->
          <p
            v-else
            class="rounded-lg border border-gray-200 bg-gray-50 px-3 py-2 text-xs text-gray-600 dark:border-dark-600 dark:bg-dark-900 dark:text-gray-400"
          >
            {{ t('admin.intelligenceCheck.source.notice') }}
          </p>

          <iframe
            v-if="previewMode === 'preview'"
            :srcdoc="preview.html"
            sandbox="allow-scripts"
            class="h-[70vh] w-full rounded-lg border border-gray-200 bg-white dark:border-dark-600"
            :title="preview.title"
          />
          <!-- 纯文本展示原文：pre 里的插值由 Vue 转义，标签只会显示成字符，不会变成元素。
               开始标签后紧跟 <code> 是为了不引入多余空白——字节数要跟库里的原文严格对得上。 -->
          <pre
            v-else
            data-testid="intelligence-check-source"
            class="h-[70vh] w-full overflow-auto whitespace-pre rounded-lg border border-gray-200 bg-gray-50 p-3 text-xs leading-relaxed text-gray-800 dark:border-dark-600 dark:bg-dark-900 dark:text-gray-200"
          ><code>{{ preview.html }}</code></pre>
        </div>
      </BaseDialog>
    </div>
  </AppLayout>
</template>

<script lang="ts">
// 这一段是「7 天分桶」的纯计算，放在普通 <script> 里而不是 <script setup> 里，
// 因为 <script setup> 里的定义无法被单测直接 import —— 时间分桶是最容易出错、
// 也最值得单独测的一段逻辑（时区、跨天、空桶），抽出来才测得动。

/** 时间轴展示的自然日数量：含今天一共 7 天（今天 + 往前 6 天）。 */
export const ADMIN_TIMELINE_DAYS = 7

/** 分桶只关心这两列，所以不依赖全局的 IntelligenceCheckRun 类型，单测能直接喂字面量。 */
export interface AdminRunDayRun {
  id: number
  created_at: string
}

/** 一个自然日里的跑测记录集合（只是分桶结果，还没变成卡片）。 */
export interface AdminRunDay<T extends AdminRunDayRun = AdminRunDayRun> {
  /** 该天本地 00:00 的时间戳，既当 Map 键也当渲染键。 */
  key: number
  date: Date
  runs: T[]
}

/**
 * 把任意时刻归到它所在的本地自然日 00:00。
 * 用本地时间而不是 UTC：主人说的「今天」是墙上挂钟的今天；
 * 用 UTC 分桶的话，晚上 8 点之后跑的记录会被算到「明天」那一格里。
 */
export function startOfLocalDay(moment: Date): Date {
  return new Date(moment.getFullYear(), moment.getMonth(), moment.getDate())
}

/**
 * 7 天窗口的起点 = 本地今天 00:00 往前推 6 天（今天算第 1 天）。
 * 这个值同时用于两处：列表请求的 since（服务端按 created_at 过滤）和分桶边界。
 * 两边必须由同一个函数算出来，否则会出现「接口取回来了但页面里没有这一格」的错位。
 */
export function adminTimelineWindowStart(now: Date = new Date()): Date {
  const start = startOfLocalDay(now)
  start.setDate(start.getDate() - (ADMIN_TIMELINE_DAYS - 1))
  return start
}

/**
 * 把跑测记录按本地自然日分桶，返回「今天 → 6 天前」共 7 个桶。
 * 空桶必须保留：时间轴要画出「这天没有跑测」的刻度，抽掉整行就看不出来缺哪天了。
 * 窗口外的记录直接丢掉；时间比「现在」还晚的记录（服务端/浏览器时钟有偏差）归到今天的桶，
 * 宁可日期标错也不让记录凭空消失。
 */
export function buildAdminRunDays<T extends AdminRunDayRun>(
  runs: T[],
  now: Date = new Date(),
  days: number = ADMIN_TIMELINE_DAYS
): AdminRunDay<T>[] {
  const dayCount = Math.max(1, days)
  const todayStart = startOfLocalDay(now)
  const buckets = new Map<number, AdminRunDay<T>>()
  const ordered: AdminRunDay<T>[] = []
  for (let offset = 0; offset < dayCount; offset += 1) {
    const date = new Date(todayStart.getTime())
    date.setDate(date.getDate() - offset)
    const bucket: AdminRunDay<T> = { key: date.getTime(), date, runs: [] }
    buckets.set(bucket.key, bucket)
    ordered.push(bucket)
  }
  const todayKey = ordered[0].key
  const windowStart = ordered[ordered.length - 1].key

  for (const run of runs) {
    const created = new Date(run.created_at)
    // created_at 解析不出来时直接跳过：分不到任何一天，也不该硬塞进今天。
    if (Number.isNaN(created.getTime())) continue
    const dayKey = startOfLocalDay(created).getTime()
    if (dayKey < windowStart) continue
    const bucket = buckets.get(dayKey > todayKey ? todayKey : dayKey)
    if (!bucket) continue
    bucket.runs.push(run)
  }

  // 后端已按 created_at 倒序返回；这里再排一次，同一天内的顺序就不依赖接口实现。
  for (const bucket of ordered) {
    bucket.runs.sort((left, right) => {
      const delta = new Date(right.created_at).getTime() - new Date(left.created_at).getTime()
      return delta !== 0 ? delta : right.id - left.id
    })
  }
  return ordered
}
</script>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { IntelligenceCheckReviewVerdict } from '@/api/admin/intelligenceCheck'
import {
  intelligenceCheckPublicAPI,
  type IntelligenceCheckPublicCard
} from '@/api/intelligenceCheckPublic'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import type { AccountListItem, IntelligenceCheckRun } from '@/types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'

const { t } = useI18n()
const appStore = useAppStore()
const authStore = useAuthStore()
// 同一页面服务两种身份：管理员看最近 7 天的时间轴（账号真身数据），普通登录用户只看脱敏作品墙。
const isAdmin = computed(() => authStore.isAdmin)

/**
 * 卡片状态。它同时吸收「跑测执行状态」与「人工评审结论」两件事，两者绝不能混为一谈：
 *   - unknown    = 已产出作品，等待管理员评审（后端 verdict=unknown）
 *   - pass/fail  = 管理员评的通过 / 不通过
 *   - runFailed  = 跑测执行失败（超时 / 未配模型 / 没抽出作品 / 中断），没有作品，无从评审
 *   - running    = 排队中或跑测中
 *   - untested   = 还没有跑测记录
 */
type CardVerdict = 'pass' | 'fail' | 'unknown' | 'runFailed' | 'running' | 'untested'

interface CheckCard {
  /**
   * 卡片与缩略图缓存的唯一键 = 这一次跑测的 run.id。
   * 管理端一个账号在 7 天里会出现多次，账号 id 在这里不唯一；
   * 普通用户侧从公开接口的 artifact_url 末尾解析，解析不出时为 0（不参与缓存）。
   */
  runId: number
  /** 账号 id：管理员侧用于触发重跑；普通用户侧是公开作品墙的展示序号。 */
  accountId: number
  displayName: string
  metaLine: string
  detailLine: string
  badgeLabel: string
  badgeClass: string
  verdict: CardVerdict
  enabled: boolean
  running: boolean
  /** 评审请求提交中（仅管理员侧可能为 true）。 */
  reviewing: boolean
  /** 该卡片是否可评审：跑测成功且产出了作品，与后端评审接口的准入条件一致。 */
  canReview: boolean
  /**
   * 这条记录是不是「今天」的（本地自然日，与时间轴分桶同一把尺子）。
   *
   * 2026-12-01 主人要求：只有**当天**的模型记录才出现「通过 / 不通过 / 重跑」三个入口；
   * 历史日子的记录只当结果留档看，不再给任何操作按钮，避免翻旧记录时误评审 / 误重跑。
   */
  isToday: boolean
  /** 评审状态提示行（待评审 / 已完成评审）；无话可说时为空串，整行不渲染。 */
  reviewNote: string
  reviewNoteClass: string
  /**
   * 失败原因（2026-12-12 主人：「出问题之后把报错发给管理员即可」）。
   *
   * 之前失败卡片只有一个「执行失败」徽章，`error_code` / `error_message` 明明已经入库
   * （迁移 243 的两个字段、管理接口也一直在下发），页面上却一个字都不显示 ——
   * 要查为什么失败只能连数据库。这里把「人话 + 上游原文摘要」摆到卡面上，
   * 全文放 title（悬停可看），不占版面。
   * 空串 = 这次没有错误（成功 / 跑测中 / 未跑），整行不渲染。
   */
  errorText: string
  /** 悬停看全文的失败原因（含 error_code 原文）。 */
  errorTitle: string
  latestRunId: number | null
  /** 普通用户侧的作品地址（由公开接口下发，run id 从中解析）；管理员侧为空串。 */
  artifactUrl: string
  /** 作品原文的字节数提示（形如「代码 8581 字节」）；没有这个数据时为空串，整行不渲染。 */
  byteLabel: string
  /** 取作品与拼下载文件名用的 run id：管理员 = 当天这张卡的 run id，普通用户 = 从 artifact_url 解析。 */
  sourceRunId: number | null
  /** 该次跑测请求的模型名（用于下载文件名）；记录里没有时为空串。 */
  sourceModelId: string
  hasArtifact: boolean
  thumbnailHtml: string
  emptyLabel: string
  /** 作品尚未就绪（跑测中或作品加载中）：展示区显示转圈动效，而不是干巴巴一句文案。 */
  pending: boolean
  /** 跑测中（服务端事实，不是本地点击标记）：展示区要盖掉旧作品、显示转圈与实时计时。 */
  inProgress: boolean
  /** 跑测中的实时耗时（形如 18.1s），显示在转圈中心；非跑测中时为空串。 */
  elapsedLabel: string
}

const ACCOUNTS_PAGE_SIZE = 200
// 仓储把 page_size 钳到 200，传更大也只会拿回 200 条，所以按 200 分页取。
const RUNS_PAGE_SIZE = 200
// 7 天窗口最多翻 25 页（=5000 条）：主人要的是「每天的全部跑测结果」，
// 账号一多、一天跑两轮，7 天很可能上千条，10 页（2000）不够用。
// 翻页仍要留硬上限，防止接口异常（比如 since 没生效）时把页面拖死在死循环里。
const RUNS_MAX_PAGES = 25
const POLL_INTERVAL_MS = 5000
const NOTICE_TIMEOUT_MS = 5000

const BADGE_CLASSES: Record<CardVerdict, string> = {
  pass: 'bg-emerald-100 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300',
  fail: 'bg-rose-100 text-rose-700 dark:bg-rose-900/30 dark:text-rose-300',
  // 待评审是「等管理员动手」，用天蓝跟同为灰底的中性态（未跑测）区分开。
  unknown: 'bg-sky-100 text-sky-700 dark:bg-sky-900/30 dark:text-sky-300',
  runFailed: 'bg-orange-100 text-orange-700 dark:bg-orange-900/30 dark:text-orange-300',
  running: 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300',
  untested: 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300',
}

// 评审状态提示行的配色：待评审要显眼，评审完成后回归中性。
const REVIEW_NOTE_CLASSES = {
  pending: 'font-medium text-sky-600 dark:text-sky-400',
  done: 'text-gray-500 dark:text-gray-400',
} as const

/**
 * 列表接口只保证下发 verdict；评审人 / 评审时间属于评审接口的返回体。
 * 这里按可选字段读取，后端若在列表响应里补齐 reviewed_at，「评审于 X」会自动生效，
 * 补不齐就退化成「已完成评审」，不会因为字段缺席而误判成待评审。
 */
type IntelligenceCheckRunWithReview = IntelligenceCheckRun & { reviewed_at?: string | null }

// 「源状态」：账号、窗口内的跑测记录、本地发起中的账号、本地评审中的记录、已取回的作品缩略图。
const accounts = ref<AccountListItem[]>([])
// 管理端时间轴的数据源：最近 7 天（含今天）窗口内的全部跑测记录，一个 run 一张卡。
const adminRuns = ref<IntelligenceCheckRun[]>([])
const runningAccountIds = ref<number[]>([])
// 评审中的键是 run.id：卡片按 run 立卡后，同一个账号可能有好几张卡，
// 用账号 id 会让同账号的所有卡片一起转圈。
const reviewingRunIds = ref<number[]>([])
// 作品缩略图缓存：键是 run.id（不是账号 id）—— 同一个账号在 7 天里会出现多次，
// 用账号做键时后一天的卡会显示前一天的作品（旧实现踩过这个坑）。
const thumbnails = ref<Record<number, string>>({})
// 普通用户侧的脱敏作品墙：只由公开接口填充，不涉及任何 admin 数据。
const publicCards = ref<IntelligenceCheckPublicCard[]>([])

const loading = ref(false)
const batchRunning = ref(false)
const notice = ref('')
const preview = ref({
  show: false,
  title: '',
  html: '',
  byteLabel: '',
  runId: null as number | null,
  modelId: ''
})
// 弹窗里的两种看法：preview = 让沙箱 iframe 把作品渲染出来；source = 把模型输出的原文当纯文本看。
// 默认给 preview —— 平时大家看的就是它，源码是主动切过去才看的。
const previewMode = ref<'preview' | 'source'>('preview')

let thumbnailObserver: IntersectionObserver | null = null
let pollTimer: ReturnType<typeof setInterval> | null = null
let noticeTimer: ReturnType<typeof setTimeout> | null = null

const showNotice = (message: string) => {
  notice.value = message
  if (noticeTimer) clearTimeout(noticeTimer)
  noticeTimer = setTimeout(() => {
    notice.value = ''
    noticeTimer = null
  }, NOTICE_TIMEOUT_MS)
}

// 当前还在排队 / 跑测中的账号：服务端事实（窗口里有 queued/running 记录）
// 与本页刚点下的本地标记（runningAccountIds，刷新即丢）取并集。
const inFlightAccountIds = computed(() => {
  const ids = new Set<number>(runningAccountIds.value)
  for (const run of adminRuns.value) {
    if (run.status === 'queued' || run.status === 'running') ids.add(run.account_id)
  }
  return [...ids]
})

// 「全部重跑」能点的前提：至少有一个启用了智力检测、且当前不在跑测中的账号。
// 注意统计口径是「账号」而不是「卡片」：同一天同一账号出现多张卡也只该触发一次。
const runnableCount = computed(() => {
  if (!isAdmin.value) return 0
  const inFlight = new Set(inFlightAccountIds.value)
  return enabledAccounts.value.filter(account => !inFlight.has(account.id)).length
})

// 可评审 = 后端评审接口的准入条件：跑测完成（status=completed）且产出了作品。
// 判断顺序很关键：执行失败必须排在 verdict 之前，否则「跑测挂了」会被显示成
// 管理员评的「不通过」——那是两个完全不同的结论。
const isReviewable = (
  run: { status?: string; has_html?: boolean } | undefined,
  hasArtifact: boolean
) => run?.status === 'completed' && hasArtifact

// 判定只读 status / verdict / has_html：管理员记录与公开脱敏卡片共用这一套映射。
const verdictOf = (
  run: { status?: string; verdict?: string } | undefined,
  running: boolean,
  hasArtifact: boolean
): CardVerdict => {
  if (running || run?.status === 'queued' || run?.status === 'running') return 'running'
  if (!run) return 'untested'
  // 跑测本身没跑成（超时 / 未配模型 / 没抽出作品 / 被中断）：没有作品，无从评审。
  if (!isReviewable(run, hasArtifact)) return 'runFailed'
  if (run.verdict === 'pass') return 'pass'
  if (run.verdict === 'fail') return 'fail'
  // 已产出作品但 verdict 还是 unknown：等管理员人工评审。
  return 'unknown'
}

const badgeLabelFor = (verdict: CardVerdict) => {
  if (verdict === 'pass') return t('admin.intelligenceCheck.badge.pass')
  if (verdict === 'fail') return t('admin.intelligenceCheck.badge.fail')
  if (verdict === 'runFailed') return t('admin.intelligenceCheck.badge.runFailed')
  if (verdict === 'running') return t('admin.intelligenceCheck.badge.running')
  if (verdict === 'untested') return t('admin.intelligenceCheck.badge.untested')
  return t('admin.intelligenceCheck.badge.unknown')
}

// 评审状态提示行（仅管理员侧调用）：待评审时催一句，评完标出结论时间。
const reviewNoteFor = (verdict: CardVerdict, reviewedAt: string) => {
  if (verdict === 'unknown') return t('admin.intelligenceCheck.card.reviewHint')
  if (verdict !== 'pass' && verdict !== 'fail') return ''
  return reviewedAt
    ? t('admin.intelligenceCheck.card.reviewed', { time: reviewedAt })
    : t('admin.intelligenceCheck.card.reviewedNoTime')
}

const formatDateTime = (value?: string) => {
  if (!value) return '-'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString()
}

const formatLatency = (milliseconds: number) =>
  milliseconds > 0 ? `${(milliseconds / 1000).toFixed(1)}s` : '-'

/**
 * 卡片上的代码字节数提示。
 * 刻意按「原样数字」展示，不做 KB 换算：主人要核对的是「库里这条记录到底存了多少字节」，
 * 换算过的数字跟 html_bytes 对不上，就失去了核对的意义。
 * 没有作品或后端没给字节数时返回空串，模板整行不渲染。
 */
const byteLabelFor = (run: IntelligenceCheckRun | undefined) =>
  run && run.has_html && run.html_bytes > 0
    ? t('admin.intelligenceCheck.card.sourceBytes', { bytes: run.html_bytes })
    : ''

/**
 * 失败原因（2026-12-12 主人：「出问题之后把报错发给管理员即可」）。
 *
 * 数据一直都在：`intelligence_check_runs.error_code` / `error_message`（迁移 243 就建了，
 * 管理接口一直在下发），只是页面从来没渲染过 —— 于是「执行失败」四个字背后到底是上游 503、
 * 输出被截断、还是没配模型，只能在库里查。这里把它摆到卡面上：
 *   · 卡面那行：中文人话（error_code 翻译）+ 上游原文摘要（最多 120 字）；
 *   · title 悬停：`error_code` 原码 + 完整原文（上游常把整段 JSON 塞进错误串）。
 *
 * 返回空串 = 这次没有错误（成功 / 跑测中），卡片整行不渲染。
 */
const ERROR_TEXT_MAX = 120
// vue-i18n 缺 key 时会把 key 原样返回：这时宁可显示后端原码，也不要显示一串 i18n 路径。
const errorCodeLabel = (code: string): string => {
  const raw = code.trim()
  if (!raw) return ''
  const key = `admin.intelligenceCheck.errorCode.${raw.toUpperCase()}`
  const label = t(key)
  return label === key ? raw : label
}
/** 卡面上那行：`失败原因：<人话> · <原文摘要>`。 */
const errorTextFor = (run: IntelligenceCheckRun | undefined): string => {
  if (!run) return ''
  const code = String(run.error_code ?? '').trim()
  const message = String(run.error_message ?? '').trim()
  if (!code && !message) return ''
  const brief =
    message.length > ERROR_TEXT_MAX ? `${message.slice(0, ERROR_TEXT_MAX)}…` : message
  return (
    t('admin.intelligenceCheck.card.errorPrefix') +
    [errorCodeLabel(code), brief, message.length > ERROR_TEXT_MAX
      ? t('admin.intelligenceCheck.card.errorMore')
      : '']
      .filter(Boolean)
      .join(' · ')
  )
}
/** 悬停全文：原码 + 完整报错（不做截断，排查要用原文）。 */
const errorTitleFor = (run: IntelligenceCheckRun | undefined): string => {
  if (!run) return ''
  const code = String(run.error_code ?? '').trim()
  const message = String(run.error_message ?? '').trim()
  return [code, message].filter(Boolean).join('\n')
}

// 公开接口只给 artifact_url（…/runs/123/artifact），run id 从末尾解析；解析不出返回 null。
const runIdFromArtifactUrl = (url: string) => {
  const matched = url.match(/(\d+)(?=[^\d]*$)/)
  const runId = matched ? Number(matched[1]) : 0
  return Number.isFinite(runId) && runId > 0 ? runId : null
}

// 文件名里的模型名来自上游，理论上可能带 / 或空格，落盘前统一换成安全的连字符。
const sanitizeFileToken = (value: string) =>
  value
    .trim()
    .replace(/[^A-Za-z0-9._-]+/g, '-')
    .replace(/^[-.]+|[-.]+$/g, '')

/**
 * 下载文件名：intelligence-check-<runID>-<model>.html。
 * run id 或模型名缺失时只拼能确定的那部分，绝不编造一个假 id（文件名骗人比没有文件名更糟）。
 */
const artifactFileName = (runId: number | null, modelId: string) => {
  const parts = ['intelligence-check']
  if (runId != null && runId > 0) parts.push(String(runId))
  const model = sanitizeFileToken(modelId)
  if (model) parts.push(model)
  return `${parts.join('-')}.html`
}

/**
 * 普通用户卡片第二行的「模型 · 智力等级」。
 * 模型名缺失时整行不渲染（不编造「未记录模型」——那会让人以为是系统记错了）；
 * 只有模型、没有智力等级时只显示模型名。
 * 这里刻意不带账号 id / 账号名 / 上游标识，那是管理员侧才给的信息。
 */
const formatPublicMeta = (modelId?: string, effort?: string) => {
  const model = (modelId ?? '').trim()
  if (!model) return ''
  const level = (effort ?? '').trim()
  return level
    ? t('admin.intelligenceCheck.card.publicMetaWithEffort', { model, effort: level })
    : model
}

// 跑测中卡片的耗时必须是「走着」的：后端要等跑完才回填 latency_ms，
// 在此之前界面上只能自己从 created_at 起算，否则用户看到的是一个恒定的「-」，
// 完全无法判断它是在跑还是已经卡死（这正是「以为卡住」的主要来源）。
// 统一按秒展示（哪怕超过一分钟也还是秒），与跑完后的 latency 格式保持一致。
const nowTick = ref(Date.now())
let tickTimer: ReturnType<typeof setInterval> | null = null

const startTicking = () => {
  if (tickTimer) return
  tickTimer = setInterval(() => {
    nowTick.value = Date.now()
  }, 1000)
}

const stopTicking = () => {
  if (tickTimer) {
    clearInterval(tickTimer)
    tickTimer = null
  }
}

// 已启用智力检测的账号（账号管理 → 编辑账号 → 智力检测 打开开关）。
// 用途只有两个：「全部重跑」按账号触发；一个都没启用时给引导条。
// 时间轴上的卡片是按 run 立卡的，所以这张列表不再等于卡片数。
const enabledAccounts = computed(() =>
  accounts.value.filter(account => account.extra?.intelligence_check_enabled === true)
)

// 账号 id → 账号。管理端卡片的账号名与启用状态从这里取。
// 记录里的账号可能已删、也不一定落在前 200 个账号里（账号列表只拉第一页），
// 取不到时如实退化成「账号 #id」，不编一个假名字。
const adminAccountById = computed(() => {
  const indexed: Record<number, AccountListItem> = {}
  for (const account of accounts.value) indexed[account.id] = account
  return indexed
})

// 星期的显示名：不直接用 toLocaleDateString —— 它跟浏览器语言走，
// 界面语言切成英文时日期还会冒出中文星期，跟页面其它文案对不上。
const weekdayLabelOf = (date: Date) => {
  switch (date.getDay()) {
    case 0:
      return t('admin.intelligenceCheck.timeline.weekdaySun')
    case 1:
      return t('admin.intelligenceCheck.timeline.weekdayMon')
    case 2:
      return t('admin.intelligenceCheck.timeline.weekdayTue')
    case 3:
      return t('admin.intelligenceCheck.timeline.weekdayWed')
    case 4:
      return t('admin.intelligenceCheck.timeline.weekdayThu')
    case 5:
      return t('admin.intelligenceCheck.timeline.weekdayFri')
    default:
      return t('admin.intelligenceCheck.timeline.weekdaySat')
  }
}

/**
 * 一条跑测记录 → 一张卡。
 * 管理端现在按 run 立卡（不是按账号）：同一天可能有多个账号的结果，同一个账号在
 * 7 天里也会出现多次。所以凡是「跟哪一次跑测绑定」的字段（缩略图缓存键、评审目标、
 * 预览取作品的 run id）全部用 run.id，用一个账号当键一定会串作品。
 */
const adminCardFor = (run: IntelligenceCheckRunWithReview, isToday: boolean): CheckCard => {
  const account = adminAccountById.value[run.account_id]
  const hasArtifact = Boolean(run.has_html)
  // 本地没有「这个账号正在跑」这层状态了：跑测状态一律看服务端这条记录的 status，
  // 覆盖定时任务、其它会话以及本页刚触发的那一次。
  const verdict = verdictOf(run, false, hasArtifact)
  const inProgress = verdict === 'running'
  // 只有管理员能评审，且只有「跑测成功 + 有作品」的记录才有得评。
  const canReview = verdict === 'pass' || verdict === 'fail' || verdict === 'unknown'
  const reviewedAt = run.reviewed_at ? formatDateTime(run.reviewed_at) : ''
  return {
    runId: run.id,
    accountId: run.account_id,
    // 管理员看真身：账号名 + 账号 ID，方便直接对着「账号管理」定位。
    displayName:
      account?.name ?? t('admin.intelligenceCheck.card.accountMissing', { id: run.account_id }),
    metaLine: run.reasoning_effort
      ? t('admin.intelligenceCheck.card.accountMetaWithEffort', {
          id: run.account_id,
          model: run.model_id || t('admin.intelligenceCheck.card.noModel'),
          effort: run.reasoning_effort,
        })
      : t('admin.intelligenceCheck.card.accountMeta', {
          id: run.account_id,
          model: run.model_id || t('admin.intelligenceCheck.card.noModel'),
        }),
    detailLine: t('admin.intelligenceCheck.card.detail', {
      // 跑测中从 created_at 实时起算（每秒推进），跑完后再用后端回填的真实耗时。
      latency: formatLatency(
        inProgress
          ? Math.max(0, nowTick.value - new Date(run.created_at).getTime())
          : run.latency_ms
      ),
      time: formatDateTime(run.created_at),
    }),
    badgeLabel: badgeLabelFor(verdict),
    badgeClass: BADGE_CLASSES[verdict],
    verdict,
    enabled: account?.extra?.intelligence_check_enabled === true,
    // 模板与展示逻辑一律用 inProgress（服务端判定）；running 保留但同义，
    // 避免留下第二个真相来源。
    running: inProgress,
    inProgress,
    reviewing: reviewingRunIds.value.includes(run.id),
    canReview,
    // 评审与重跑按钮只在「今天」这张卡上出现（2026-12-01 主人要求）。
    isToday,
    reviewNote: reviewNoteFor(verdict, reviewedAt),
    reviewNoteClass:
      verdict === 'unknown' ? REVIEW_NOTE_CLASSES.pending : REVIEW_NOTE_CLASSES.done,
    // 失败原因照后端原样搬上来（error_code 翻人话 + error_message 摘要），全文放 title。
    errorText: errorTextFor(run),
    errorTitle: errorTitleFor(run),
    latestRunId: run.id,
    // 管理员侧作品按 run id 取，用不到公开地址。
    artifactUrl: '',
    byteLabel: byteLabelFor(run),
    sourceRunId: run.id,
    sourceModelId: (run.model_id ?? '').trim(),
    hasArtifact,
    thumbnailHtml: thumbnails.value[run.id] ?? '',
    // 三态：跑测中说的是「生成中」，有作品但 HTML 还没取回来是「加载中」，
    // 其余（含执行失败）才是真的「暂无作品」。
    emptyLabel: inProgress
      ? t('admin.intelligenceCheck.card.generating')
      : hasArtifact
        ? t('admin.intelligenceCheck.card.pendingThumbnail')
        : t('admin.intelligenceCheck.card.noArtifact'),
    pending: inProgress || hasArtifact,
    elapsedLabel: inProgress
      ? formatLatency(Math.max(0, nowTick.value - new Date(run.created_at).getTime()))
      : '',
  }
}

// 时间轴实际渲染的 7 行。日期文本在这里就算好，模板只负责摆位置。
interface TimelineDay {
  key: number
  date: Date
  dateLabel: string
  weekdayLabel: string
  isToday: boolean
  cards: CheckCard[]
}

/**
 * 一张公开（脱敏）卡片 → 时间轴卡片。
 *
 * 与管理员卡片只差信息来源：
 *  - 名字是后端按账号固定的序号（「账号 3」），不是账号真名，也不带账号 id；
 *  - 没有评审入口、没有字节数（公开接口不给这两样）。
 * 序号跨天稳定，所以同一个账号在今天与昨天两格里显示的是同一个号。
 */
const publicCardFor = (card: IntelligenceCheckPublicCard, isToday: boolean): CheckCard => {
  const verdict = verdictOf({ status: card.status, verdict: card.verdict }, false, card.has_artifact)
  const runId = card.id ?? 0
  return {
    runId,
    accountId: card.index,
    // 后端认不出这个账号（序号为 0）时留空，不编一个「账号 0」出来。
    displayName:
      card.index > 0 ? t('admin.intelligenceCheck.accountLabel', { index: card.index }) : '',
    metaLine: formatPublicMeta(card.model_id, card.reasoning_effort),
    detailLine: t('admin.intelligenceCheck.card.detail', {
      // 跑测中同样实时起算：只显示「-」会让人以为根本没在跑。
      latency: formatLatency(
        verdict === 'running'
          ? Math.max(0, nowTick.value - new Date(card.created_at).getTime())
          : card.latency_ms
      ),
      time: formatDateTime(card.created_at),
    }),
    badgeLabel: badgeLabelFor(verdict),
    badgeClass: BADGE_CLASSES[verdict],
    verdict,
    // 普通用户只能看结果：跑测与评审的入口一律不开放，模板再用 isAdmin 兜一层。
    enabled: false,
    running: false,
    reviewing: false,
    canReview: false,
    isToday,
    reviewNote: '',
    reviewNoteClass: REVIEW_NOTE_CLASSES.done,
    // 公众墙只展示「真有作品」的记录（失败的上不了墙），所以这里永远没有失败原因。
    errorText: '',
    errorTitle: '',
    latestRunId: null,
    artifactUrl: card.artifact_url ?? '',
    // 公开接口既不返回字节数，也不保证给模型名：这里如实留空，不编造一个 0 或假名字。
    byteLabel: '',
    sourceRunId: runId > 0 ? runId : null,
    sourceModelId: (card.model_id ?? '').trim(),
    hasArtifact: card.has_artifact,
    thumbnailHtml: thumbnails.value[runId] ?? '',
    emptyLabel:
      verdict === 'running'
        ? t('admin.intelligenceCheck.card.generating')
        : card.has_artifact
          ? t('admin.intelligenceCheck.card.pendingThumbnail')
          : t('admin.intelligenceCheck.card.noArtifact'),
    pending: verdict === 'running' || card.has_artifact,
    inProgress: verdict === 'running',
    elapsedLabel:
      verdict === 'running'
        ? formatLatency(Math.max(0, nowTick.value - new Date(card.created_at).getTime()))
        : '',
  }
}

// 时间轴的数据源：两种身份都归结成「一条记录 = 一个 id + 一个真实创建时间」。
// 分桶只读这两列，所以管理员记录与脱敏卡片能走同一套 7 天逻辑。
interface TimelineSource {
  id: number
  created_at: string
  run?: IntelligenceCheckRunWithReview
  card?: IntelligenceCheckPublicCard
}

const timelineSource = computed<TimelineSource[]>(() => {
  if (isAdmin.value) {
    return adminRuns.value.map(run => ({ id: run.id, created_at: run.created_at, run }))
  }
  // 公开卡片自带 run id（后端下发的 id），「执行失败」这种没有作品的记录也有键，
  // 不会再出现同一天多张卡共用一个键、重新渲染时串位的问题。
  return publicCards.value.map(card => ({ id: card.id, created_at: card.created_at, card }))
})

const timelineDays = computed<TimelineDay[]>(() => {
  const now = new Date(nowTick.value)
  const todayKey = startOfLocalDay(now).getTime()
  return buildAdminRunDays(timelineSource.value, now).map(day => {
    const isToday = day.key === todayKey
    return {
      key: day.key,
      date: day.date,
      // 只显示「月-日」：时间轴左列是刻度，年份在这里没有意义。
      dateLabel: `${String(day.date.getMonth() + 1).padStart(2, '0')}-${String(day.date.getDate()).padStart(2, '0')}`,
      weekdayLabel: weekdayLabelOf(day.date),
      isToday,
      // 每一格只放**那天真实产生的**记录：某天没有记录就是空桶，绝不跨天借记录来填。
      // 同时把「是不是今天」交给卡片：模板按它决定要不要出评审 / 重跑按钮。
      cards: day.runs.map(item =>
        item.run ? adminCardFor(item.run, isToday) : publicCardFor(item.card!, isToday)
      ),
    }
  })
})

// 卡片完全由源状态派生，避免「本地状态」与「服务器状态」两份真相互相打架。
// 两种身份都是同一件事：时间轴每一桶里的卡拼成一维列表。
// 缩略图加载、预览弹窗查找都按 run.id 在这份列表里反查（一个 run 只出现一次）。
const cards = computed<CheckCard[]>(() => timelineDays.value.flatMap(day => day.cards))

/**
 * 拉取 7 天窗口内的全部跑测记录（后端按 created_at 倒序返回）。
 *
 * 为什么要翻页：仓储把 page_size 钳在 200（传再大也只回 200 条），
 * 而「7 天里每天的全部结果」轻松超过一页，不分页一定取不全。
 * 三个提前收工的条件（缺一不可，否则要么少取、要么空转）：
 *  - 本页不足 page_size：说明已经见底；
 *  - 已取条数 ≥ 后端回的 total：已经取全，不必再多打一次请求；
 *  - 本页最早一条已经早于 since：倒序返回，后面的页只会更早。
 * 另加 RUNS_MAX_PAGES 硬上限，防止 since 没生效之类的异常把页面卡在死循环里。
 */
const loadAdminRuns = async (since: Date) => {
  const collected: IntelligenceCheckRun[] = []
  for (let page = 1; page <= RUNS_MAX_PAGES; page += 1) {
    const response = await adminAPI.intelligenceCheck.listRuns({
      page,
      page_size: RUNS_PAGE_SIZE,
      since: since.toISOString(),
    })
    const items = response?.items ?? []
    collected.push(...items)
    if (items.length < RUNS_PAGE_SIZE) break
    // 后端回的 total 就是「since 过滤后一共多少条」：取够了就别再打下一枪。
    const total = typeof response?.total === 'number' ? response.total : 0
    if (total > 0 && collected.length >= total) break
    const oldest = items[items.length - 1]
    if (oldest && new Date(oldest.created_at).getTime() < since.getTime()) break
  }
  // 翻页期间若有新记录插入，同一条可能落在两页里：按 id 去重，后到的覆盖先到的。
  const unique = new Map<number, IntelligenceCheckRun>()
  for (const run of collected) unique.set(run.id, run)
  return [...unique.values()]
}

// 用户端**不展示**的状态：执行失败 / 取消 / 中断。
//
// 为什么单列一个常量、而不是在 filter 里写三个字面量：管理端那边一点都不用动
// （管理员要看到失败记录才知道哪台账号挂了），只有公众墙这条路要收口；
// 以后要放开某一种，只改这一行。
const USER_HIDDEN_STATUSES: readonly string[] = ['failed', 'cancelled', 'interrupted']
// 用户端作品墙：与管理端同一套「翻页取全窗口」逻辑，只是走脱敏公开接口。
// 不分页会静默少取（仓储把 page_size 钳在 200），而少取的那几天在页面上就是空白，
// 看起来像「那天没跑」，实际是被截断了 —— 这正是主人说的「不能用虚假结果凑数」。
const loadPublicCards = async (since: Date): Promise<IntelligenceCheckPublicCard[]> => {
  const collected: IntelligenceCheckPublicCard[] = []
  for (let page = 1; page <= RUNS_MAX_PAGES; page += 1) {
    const response = await intelligenceCheckPublicAPI.listPublicRuns({
      page,
      page_size: RUNS_PAGE_SIZE,
      since: since.toISOString(),
    })
    const items = response?.items ?? []
    collected.push(...items)
    if (items.length < RUNS_PAGE_SIZE) break
    const total = typeof response?.total === 'number' ? response.total : 0
    if (total > 0 && collected.length >= total) break
    const oldest = items[items.length - 1]
    if (oldest && new Date(oldest.created_at).getTime() < since.getTime()) break
  }
  // 翻页期间若有新记录插入，同一条可能落在两页里：按 run id 去重。
  const unique = new Map<number, IntelligenceCheckPublicCard>()
  for (const card of collected) unique.set(card.id, card)
  // 用户端只展示「真的跑出了作品」的记录（2026-12-10 主人：失败的不在用户端显示）。
  // 后端已在 SQL 里排掉这三种状态（public handler 的 ExcludeStatuses），这里再挡一道：
  // 老版本后端还没更新时，前端也不会把失败卡画到公众墙上 —— 两边都不指望对方。
  // 用户端只展示「真有作品」的记录（2026-12-11 主人：待评审但没出土的也不能给用户看）。
  // 后端已在 SQL 里加了 has_html = TRUE，这里再挡一道：老后端 / 缓存响应也不会漏出空框。
  return [...unique.values()].filter(
    (card) => !USER_HIDDEN_STATUSES.includes(card.status) && card.has_artifact === true,
  )
}

// 手动触发后把服务端刚建的这条 queued 记录立刻插进列表：
// 卡片当场变成「跑测中 + 转圈 + 计时」，不必等下一轮轮询落地才出现。
const upsertAdminRun = (run: IntelligenceCheckRun | null | undefined) => {  if (!run?.id) return
  adminRuns.value = [run, ...adminRuns.value.filter(item => item.id !== run.id)]
}

// 「取作品 HTML」的唯一入口：缩略图与全屏预览都走它，按身份选接口。
const fetchArtifactHtml = async (card: CheckCard): Promise<string> => {
  if (isAdmin.value) {
    if (card.latestRunId == null) throw new Error(t('admin.intelligenceCheck.error.load'))
    return adminAPI.intelligenceCheck.getArtifact(card.latestRunId)
  }
  // 普通用户：卡片自带 run id（公开接口下发的 id）；万一老缓存里没有，再从
  // artifact_url（…/runs/123/artifact）末尾解析。
  const runId = card.runId > 0 ? card.runId : runIdFromArtifactUrl(card.artifactUrl)
  if (runId == null || runId <= 0) throw new Error(t('admin.intelligenceCheck.error.load'))
  return intelligenceCheckPublicAPI.getPublicArtifact(runId)
}

// 缩略图缓存的键是 run.id。一次跑测的作品永远不会变，所以按 run 缓存不会再出现
// 「重跑之后还显示上一版」的问题 —— 重跑产生的是新 run，自然就是新的缓存键；
// 反过来说，按账号 id 做键时，同一个账号 7 天里的几张卡会互相顶掉，显示错作品。
const loadThumbnail = async (runId: number) => {
  const card = cards.value.find(item => item.runId === runId)
  if (!card?.hasArtifact) return
  if (thumbnails.value[runId]) return
  try {
    const html = await fetchArtifactHtml(card)
    if (!html) return
    thumbnails.value = { ...thumbnails.value, [runId]: html }
  } catch {
    // 缩略图是锦上添花，取不到就保留占位文案，不打扰用户。
  }
}

// 缩略图只在卡片进入视口时才取，避免账号多时一次性打满作品原文接口。
//
// unobserve 的时机是这里的关键：只有「确实拿到作品 HTML」才停止观察。
// 如果卡片还卡在跑测中（暂无作品）就 unobserve，那么等跑测完成、作品真的出现时，
// 观察器早已不再看这张卡片 —— 表现就是「作品加载中…」永远不动，
// 必须整体刷新页面（重新 mount 才会重新 observe）才能显示出来。
const observeThumbnails = () => {
  thumbnailObserver?.disconnect()
  if (typeof IntersectionObserver === 'undefined') return
  thumbnailObserver = new IntersectionObserver(
    entries => {
      for (const entry of entries) {
        if (!entry.isIntersecting) continue
        const runId = Number((entry.target as HTMLElement).dataset.runId)
        if (!Number.isFinite(runId) || runId <= 0) continue
        // 加载完成后再决定是否收工：有作品就停，没作品就继续等它出现。
        void loadThumbnail(runId).then(() => {
          const card = cards.value.find(item => item.runId === runId)
          if (card?.thumbnailHtml) thumbnailObserver?.unobserve(entry.target)
        })
      }
    },
    { rootMargin: '200px' }
  )
  document.querySelectorAll('[data-run-id]').forEach(element => thumbnailObserver?.observe(element))
}

const stopPolling = () => {
  if (pollTimer) {
    clearInterval(pollTimer)
    pollTimer = null
  }
}

// 是否还有跑测在途。既包括本页刚触发的（runningAccountIds 是本地状态、刷新即丢），
// 也包括服务端仍在 queued / running 的记录 —— 后者才是刷新页面后唯一可靠的信号。
// 只看本地状态会导致「刷新之后永远不再自动更新」，用户只能靠手动刷新碰运气。
const hasInFlightRuns = computed(() => inFlightAccountIds.value.length > 0)

const startPolling = () => {
  if (pollTimer) return
  pollTimer = setInterval(() => {
    if (!hasInFlightRuns.value) {
      stopPolling()
      return
    }
    void load(true)
  }, POLL_INTERVAL_MS)
}

const load = async (silent = false) => {
  if (!silent) loading.value = true
  try {
    // 普通用户没有 admin 权限：只调脱敏公开接口，绝不触碰任何 admin API。
    // 2026-12-01 起它跟管理端一样按 7 天窗口取**全部**记录（不再只取每账号最新一条），
    // 前端再按本地自然日分格 —— 每格只放那天的结果，不跨天借记录。
    if (!isAdmin.value) {
      publicCards.value = await loadPublicCards(adminTimelineWindowStart(new Date()))
      return
    }
    // since 与分桶边界由同一个函数算：请求窗口和页面窗口必须是同一个 7 天，
    // 否则会出现「接口取回来了却不在任何一格」或者「某一格永远空着」。
    const since = adminTimelineWindowStart(new Date())
    const [accountPage, runs] = await Promise.all([
      adminAPI.accounts.list(1, ACCOUNTS_PAGE_SIZE, { sort_by: 'id', sort_order: 'asc' }),
      loadAdminRuns(since),
    ])
    accounts.value = accountPage?.items ?? []
    adminRuns.value = runs
    // 本地「发起中」标记必须跟着服务端事实收敛：只要它还挂着，「全部重跑」就会
    // 一直跳过这个账号，哪怕服务端早已跑完。看不到这个账号的任何记录时保持原样
    // （刚发起、列表还没刷到），一旦看到明确终态就摘掉标记。
    runningAccountIds.value = runningAccountIds.value.filter(id => {
      const runsOfAccount = adminRuns.value.filter(run => run.account_id === id)
      if (!runsOfAccount.length) return true
      return runsOfAccount.some(run => run.status === 'queued' || run.status === 'running')
    })
  } catch (error: any) {
    if (!silent) appStore.showError(error?.message || t('admin.intelligenceCheck.error.load'))
  } finally {
    if (!silent) loading.value = false
  }
  // 数据落地后按最新事实决定是否继续轮询：有在途跑测就自动跟着刷新，跑完自动停，
  // 用户不必盯着页面手动刷（这正是「刷新后一直停在跑测中」的根因）。
  if (hasInFlightRuns.value) startPolling()
  else stopPolling()
  // 计时器与轮询同生共死：只有在途跑测才需要每秒推进耗时，跑完就停，不空转。
  if (hasInFlightRuns.value) startTicking()
  else stopTicking()
}

const triggerRun = async (accountId: number) => {
  // 手动跑测是管理员专属：普通用户侧按钮已隐藏，这里再兜一层，确保永不发出 createRun。
  if (!isAdmin.value) return false
  if (!runningAccountIds.value.includes(accountId)) {
    runningAccountIds.value = [...runningAccountIds.value, accountId]
  }
  try {
    const created = await adminAPI.intelligenceCheck.createRun({ account_id: accountId })
    // 服务端刚建的这条 queued 记录立刻上墙：今天那一格当场多出一张「跑测中 + 转圈 + 计时」
    // 的卡，而不是等下一轮轮询才出现（也不再去动历史卡片的缩略图缓存 —— 它记录的是
    // 那一次跑测的作品，重跑不影响它）。
    upsertAdminRun(created)
    startPolling()
    // 立刻开始计时，不必等下一轮轮询落地，点下去就能看到秒数在走。
    startTicking()
    // 再拉一次权威列表：把账号启用状态、7 天窗口边界与其它会话触发的跑测一起对齐，
    // 同时让本地「发起中」标记按服务端事实收敛。
    void load(true)
    return true
  } catch (error: any) {
    runningAccountIds.value = runningAccountIds.value.filter(id => id !== accountId)
    appStore.showError(error?.message || t('admin.intelligenceCheck.error.trigger'))
    return false
  }
}

const runOne = async (card: CheckCard) => {
  // 与按钮同一道闸：历史日子的记录不给重跑入口，这里再兜一层，
  // 免得以后别处（快捷键、右键菜单之类）直接调进来把它重新跑一遍。
  // 顶部的「全部重跑」不经过这里，它按账号触发，不受单张卡片的日期限制。
  if (!card.isToday) return
  // 提交后不再弹横幅：卡片立刻变成「跑测中 + 转圈 + 实时计时」，
  // 这本身就是最直接、最靠近注意力的反馈，再叠一条提示只是噪音。
  await triggerRun(card.accountId)
}

const runAll = async () => {
  // 按「账号」触发，不按「卡片」触发：同一个账号在 7 天里可能有多张卡，
  // 按卡片遍历会把同一个账号重复点好几次。
  const inFlight = new Set(inFlightAccountIds.value)
  const targets = enabledAccounts.value.filter(account => !inFlight.has(account.id))
  if (!targets.length) return
  batchRunning.value = true
  try {
    for (const account of targets) {
      // 串行触发：单次批量跑测不该把上游账号同时打满。
      // 同样不弹提示，卡片状态就是反馈。
      await triggerRun(account.id)
    }
  } finally {
    batchRunning.value = false
  }
}

// 人工评审：只有管理员能点，后端只接受「跑测成功且产出了作品」的记录。
// 评审成功后静默刷新，让徽章、统计与评审时间一起跟上（不打断管理员连续评审的节奏）。
const review = async (card: CheckCard, verdict: IntelligenceCheckReviewVerdict) => {
  // 评审是管理员专属动作：普通用户侧按钮不渲染，这里再兜一层，确保永不发出 reviewRun。
  // 2026-12-01 主人要求：历史日子的记录也不许评审，按钮不渲染 + 这里同样拦一下。
  if (!isAdmin.value || !card.isToday || !card.canReview || card.reviewing) return
  if (card.latestRunId == null) return
  reviewingRunIds.value = [...reviewingRunIds.value, card.runId]
  try {
    const result = await adminAPI.intelligenceCheck.reviewRun(card.latestRunId, verdict)
    await load(true)
    const verdictLabel =
      verdict === 'pass'
        ? t('admin.intelligenceCheck.card.approve')
        : t('admin.intelligenceCheck.card.reject')
    showNotice(
      result?.status_synced
        ? t('admin.intelligenceCheck.reviewSubmittedSynced', { verdict: verdictLabel })
        : t('admin.intelligenceCheck.reviewSubmitted', { verdict: verdictLabel })
    )
  } catch (error: any) {
    appStore.showError(error?.message || t('admin.intelligenceCheck.error.review'))
  } finally {
    reviewingRunIds.value = reviewingRunIds.value.filter(id => id !== card.runId)
  }
}

const openPreview = async (card: CheckCard) => {
  if (!card.hasArtifact) return
  try {
    const html = await fetchArtifactHtml(card)
    // 每次打开都回到「预览」：主人平时看的就是它，源码要主动切过去。
    previewMode.value = 'preview'
    preview.value = {
      show: true,
      title: card.displayName,
      html,
      byteLabel: card.byteLabel,
      runId: card.sourceRunId,
      modelId: card.sourceModelId
    }
  } catch (error: any) {
    appStore.showError(error?.message || t('admin.intelligenceCheck.error.load'))
  }
}

const closePreview = () => {
  previewMode.value = 'preview'
  preview.value = { show: false, title: '', html: '', byteLabel: '', runId: null, modelId: '' }
}

// 把作品原文存成 .html：用 Blob + a[download]，不经过后端，也不做任何内容改写
// ——下载下来的必须与库里存的那一串字节一致，否则「拿到代码」就没有意义。
const downloadSource = () => {
  const html = preview.value.html
  if (!html) return
  try {
    const blob = new Blob([html], { type: 'text/html;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = artifactFileName(preview.value.runId, preview.value.modelId)
    document.body.appendChild(link)
    link.click()
    document.body.removeChild(link)
    // 立刻 revoke 在部分浏览器里会把刚发起的下载掐掉，所以等一拍再回收。
    setTimeout(() => URL.revokeObjectURL(url), 0)
  } catch (error: any) {
    appStore.showError(error?.message || t('admin.intelligenceCheck.source.downloadFailed'))
  }
}

// 复制原文到剪贴板。剪贴板 API 在非安全上下文 / 旧浏览器里可能没有，兜成一条明确提示，
// 而不是静默失败（静默失败会让人以为复制成功了）。
const copySource = async () => {
  const html = preview.value.html
  if (!html) return
  if (!navigator.clipboard?.writeText) {
    appStore.showError(t('admin.intelligenceCheck.source.copyFailed'))
    return
  }
  try {
    await navigator.clipboard.writeText(html)
    showNotice(t('admin.intelligenceCheck.source.copied'))
  } catch {
    appStore.showError(t('admin.intelligenceCheck.source.copyFailed'))
  }
}

// 重新挂观察器的时机有两类：卡片增删，以及「作品从无到有」。
// 只盯 cards.length 会漏掉后者 —— 跑测完成后卡片是原地变化（数量不变，
// 但 hasArtifact 从 false 变 true），此时新出现的作品需要被重新观察才会加载。
// 键用 run.id：它是卡片与缩略图缓存的唯一标识，账号 id 在这里不唯一。
watch(
  () => cards.value.map(card => `${card.runId}:${card.hasArtifact ? 1 : 0}`).join(','),
  async () => {
    await nextTick()
    observeThumbnails()
  }
)

onMounted(() => {
  void load()
})

onBeforeUnmount(() => {
  thumbnailObserver?.disconnect()
  thumbnailObserver = null
  stopPolling()
  stopTicking()
  if (noticeTimer) clearTimeout(noticeTimer)
})
</script>

