<template>
  <!--
    模型价格卡：一张卡 = 一个模型。

    从上到下的顺序是照 totokens.cc/monitor 的截图来的，而且这个顺序本身就是阅读顺序：
      1. 徽章行     —— 先说「这是哪家的」，一行小字就够，不占视觉重量
      2. 模型名     —— 卡片里唯一的大号粗体，一眼定位
      3. 倍率        —— 2026-11-26 起只剩一枚「倍率 x」胶囊（渠道/分组名不再显示）；
                        最右边固定写死「每 1M tokens」，避免看价格时算错单位
      4. 分隔线 + 健康条 —— 先说「这条渠道靠不靠谱」，再给价格；不靠谱的价再便宜也没意义
      5. 价格双框   —— 同一组价格里左边本站、右边官方，紧挨着放才好对比
      6. 底部补充   —— Ultra Fast 倍率 / 也支持该模型的分组

    卡片本身是白底 + 极淡的边框 + 很轻的阴影：底色用的是浅灰绿背景，
    白卡浮在上面只需要一点点层次，阴影给重了就会变得像后台报表。
  -->
  <article
    class="group flex flex-col gap-2.5 rounded-2xl border border-gray-200/80 bg-white p-4 shadow-[0_1px_2px_rgba(15,23,42,0.04)] transition-colors hover:border-gray-300 dark:border-dark-700 dark:bg-dark-800 dark:hover:border-dark-600"
    data-testid="model-price-card"
    :data-model="model"
    :data-health="health"
  >
    <!--
      ① 徽章 + 模型名 + 倍率（2026-12-10 主人合并成一行）

      主人原话：「卡片中的左上角会有 @OpenAI、@Anthropic 等标识，现在需要把该标识对应右侧
      『最低价』去掉，然后把模型名和对应的倍率放过去」。

      所以这一行现在是：左边徽章（这是哪家的）、中间模型名（一眼定位）、右边倍率胶囊（有多便宜）。
      被删掉的两处：
        · 右边那个「最低价」小字 —— 每张卡都是最低价，写着等于没说，位置腾出来给模型名；
        · 原来单独占一行的模型名 h3、和再下面一行的倍率行 —— 合并进这一行，卡片整体矮了两行，
          一屏能多看见一张卡。

      为什么模型名放中间而不是最左：徽章是「家的标识」，先看到它才知道后面这串名字是谁的模型；
      倍率贴最右是因为它要和下面的价格框右对齐，扫一列下来数字在一条竖线上。
    -->
    <div class="flex items-center gap-2">
      <span
        class="shrink-0 rounded-md border border-emerald-200/70 bg-emerald-50 px-1.5 py-[1px] font-mono text-[11px] font-semibold leading-4 tracking-wide text-emerald-700 dark:border-emerald-900/60 dark:bg-emerald-950/40 dark:text-emerald-300"
        data-testid="model-platform-badge"
        >@{{ platform }}</span
      >
      <h3
        class="min-w-0 flex-1 truncate font-mono text-[13px] font-bold tracking-tight text-gray-900 dark:text-dark-50"
        :title="model"
      >
        {{ model }}
      </h3>
      <span
        class="inline-flex shrink-0 items-baseline gap-1 rounded-md border border-gray-200 bg-gray-50 px-1.5 py-[2px] dark:border-dark-700 dark:bg-dark-700/40"
        :title="groupName || undefined"
      >
        <span class="text-[11px] font-medium leading-none text-gray-500 dark:text-dark-400">倍率</span>
        <span
          class="font-mono text-[13px] font-bold leading-none tabular-nums text-gray-900 dark:text-dark-50"
          title="倍率 = 本站输入 ÷ 官方输入"
          data-testid="model-ratio"
          >{{ ratioText }}</span
        >
      </span>
    </div>

    <!--
      ④ 分隔线 + 健康条：卡片里唯一一条横线，把「来源信息」和「价格」切开。
      v-if="showHealth"：广场页的渠道健康总开关（公开设置
      model_plaza_channel_health_enabled）关着时，后端连数据都不返回，
      这一整行（连分隔线）就都不画 —— 画一条灰条会让人以为我们采集坏了。

      probes：把后端的逐次探测序列（channel_health.probes）原样交给健康行，
      那排竖条只认它；没有就空着（灰虚线框），不再用样本数造点。
    -->
    <div
      v-if="showHealth"
      class="mt-0.5 border-t border-dashed border-gray-100 dark:border-dark-700"
    >
      <div class="pt-2">
        <ModelHealthBar
          :healthy="health"
          :success-rate="successRate"
          :window-label="healthWindowLabel"
          :tooltip="healthTooltip"
          :probes="probes"
        />
      </div>
    </div>

    <!--
      ⑤ 价格两个框：「本站售价」在上、「官方售价」在下，一个框一份完整的价目。

      为什么两个框**上下叠**而不是左右并排（2026-11-23 主人看图后定的）：
        卡片是四列布局，一张卡也就 290px 宽。两个框左右一分，每个格子只剩 40px 左右，
        「缓存创建 12h」这种四字标签会被折成三行（缓存创/建/12h），比不放还难读。
        上下叠以后每个框独占整卡宽度，就能 1:1 照搬 totokens.cc/monitor 截图的排法 ——
        **一个指标一个小格子，标签在上、价格在下**，顺序固定
        输入 / 缓存创建 / 缓存创建 12h / 缓存输入，输出单独占一整行（它通常最贵，占整行最醒目）。

      两框的差别只靠颜色和字重表达：本站售价绿描边 + 绿标题 + 最深最大的数字；
      官方售价整框发灰、字号小一档。这样扫一眼就知道哪个是我们收的价。
    -->
    <div class="flex flex-col gap-1.5">
      <!--
        价格小胶囊行：多档 / 分时倍率 / 非 token 计费三件事全部塞在这一行。
        为什么必须有小胶囊：卡片五个价目格只认 token 单价，「按次 0.03 元」这类模型
        上格子全是「—」、分时价也只摆标准档那一份 —— 不标出来就会被读成「价格丢了」。
        三枚胶囊同一个样式，和主价格拉开层次，不抢绿框的视觉重心。
      -->
      <div
        v-if="tierCount > 1 || timePricingLabel || billingLabel"
        class="flex flex-wrap items-center gap-1"
      >
        <!--
          多档模型（按上下文长度分档）：卡片只摆首档单价，用这枚小胶囊把「还有别的档」说清楚，
          鼠标停上去给出每一档的阈值和单价（title）。不写这一句，客户会把首档价当成全程价。
        -->
        <span
          v-if="tierCount > 1"
          class="inline-flex items-center rounded-md border border-gray-200 bg-gray-50 px-1.5 py-[1px] text-[11px] leading-4 text-gray-500 dark:border-dark-700 dark:bg-dark-700/40 dark:text-dark-300"
          :title="tierTooltip"
          data-testid="tier-count-chip"
          >共 {{ tierCount }} 档 · 按上下文长度</span
        >
        <!-- 分时倍率：鼠标停上去看每一段的时段与倍率（不挂的话用户以为分时价没了） -->
        <span
          v-if="timePricingLabel"
          class="inline-flex items-center rounded-md border border-amber-200/70 bg-amber-50 px-1.5 py-[1px] text-[11px] leading-4 text-amber-700 dark:border-amber-900/50 dark:bg-amber-950/30 dark:text-amber-300"
          :title="timePricingTooltip"
          data-testid="time-pricing-chip"
          >{{ timePricingLabel }}</span
        >
        <!-- 计费方式：按次 / 按图片计费的模型五个价目格都是「—」，这枚胶囊负责说清「不是没价，是不按 token 算」 -->
        <span
          v-if="billingLabel"
          class="inline-flex items-center rounded-md border border-gray-200 bg-gray-50 px-1.5 py-[1px] text-[11px] leading-4 text-gray-500 dark:border-dark-700 dark:bg-dark-700/40 dark:text-dark-300"
          data-testid="billing-mode-chip"
          >{{ billingLabel }}</span
        >
      </div>

      <!-- 本站售价：绿色描边 + 绿标题，数字用最深的颜色，是全卡的视觉重心 -->
      <div
        class="min-w-0 rounded-xl border border-emerald-200/70 bg-emerald-50/40 p-1.5 dark:border-emerald-900/50 dark:bg-emerald-950/20"
        data-testid="price-ours"
      >
        <!--
          标题行右边补上「每 1M tokens」：2026-12-10 头部合并成一行之后，原来挂在倍率右边的
          计价单位没地方写了。它必须留在卡上 —— 不写单位，$0.1 会被读成「一次一毛」。
        -->
        <div class="flex items-baseline justify-between gap-1 px-0.5 pb-1">
          <span class="whitespace-nowrap text-[11px] font-semibold leading-3 text-emerald-600 dark:text-emerald-400">本站售价</span>
          <span class="whitespace-nowrap text-[11px] leading-3 text-gray-400 dark:text-dark-500" data-testid="price-unit">{{ priceUnitLabel }}</span>
        </div>
        <div class="grid grid-cols-2 gap-1">
          <div class="rounded-md border border-gray-100 bg-white px-1.5 py-1 dark:border-dark-700 dark:bg-dark-800">
            <div class="whitespace-nowrap text-[11px] leading-3 text-gray-400 dark:text-dark-500">输入</div>
            <div class="mt-0.5 font-mono text-[13px] font-bold leading-5 tabular-nums text-gray-900 dark:text-dark-50" data-testid="price-ours-input">{{ usd(ours.input) }}</div>
          </div>
          <div class="rounded-md border border-gray-100 bg-white px-1.5 py-1 dark:border-dark-700 dark:bg-dark-800">
            <div class="whitespace-nowrap text-[11px] leading-3 text-gray-400 dark:text-dark-500">缓存创建</div>
            <div class="mt-0.5 font-mono text-[13px] font-semibold leading-4 tabular-nums text-gray-900 dark:text-dark-100" data-testid="price-ours-cache-write">{{ usd(ours.cacheWrite) }}</div>
          </div>
          <div class="rounded-md border border-gray-100 bg-white px-1.5 py-1 dark:border-dark-700 dark:bg-dark-800">
            <div class="whitespace-nowrap text-[11px] leading-3 text-gray-400 dark:text-dark-500">缓存创建 12h</div>
            <div class="mt-0.5 font-mono text-[13px] font-semibold leading-4 tabular-nums text-gray-900 dark:text-dark-100" data-testid="price-ours-cache12h">{{ usd(ours.cacheWrite12h) }}</div>
          </div>
          <div class="rounded-md border border-gray-100 bg-white px-1.5 py-1 dark:border-dark-700 dark:bg-dark-800">
            <div class="whitespace-nowrap text-[11px] leading-3 text-gray-400 dark:text-dark-500">缓存输入</div>
            <div class="mt-0.5 font-mono text-[13px] font-semibold leading-4 tabular-nums text-gray-900 dark:text-dark-100" data-testid="price-ours-cache-read">{{ usd(ours.cacheRead) }}</div>
          </div>
          <div class="col-span-2 rounded-md border border-gray-100 bg-white px-1.5 py-1 dark:border-dark-700 dark:bg-dark-800">
            <div class="whitespace-nowrap text-[11px] leading-3 text-gray-400 dark:text-dark-500">输出</div>
            <div class="mt-0.5 font-mono text-[13px] font-semibold leading-4 tabular-nums text-gray-900 dark:text-dark-100" data-testid="price-ours-output">{{ usd(ours.output) }}</div>
          </div>
        </div>
      </div>

      <!--
        官方售价：完全同一套排法，只是更灰、字号小一档 —— 一看就知道是拿来对照的，不是主角。
        v-if="showOfficial"：生图卡片**不要官方售价**（2026-12-10 主人：「对应的卡片内不需要官方售价」）——
        生图按张计价，和官方 token 价放一起只会让人对着两个不同单位比价。
      -->
      <div
        v-if="showOfficial"
        class="min-w-0 rounded-xl border border-gray-200/80 bg-gray-50/70 p-1.5 dark:border-dark-700 dark:bg-dark-900/50"
        data-testid="price-official"
      >
        <div class="whitespace-nowrap px-0.5 pb-1 text-[11px] leading-3 text-gray-400 dark:text-dark-500">官方售价</div>
        <div class="grid grid-cols-2 gap-1">
          <div class="rounded-md border border-gray-100 bg-white/70 px-1.5 py-1 dark:border-dark-700 dark:bg-dark-800/50">
            <div class="whitespace-nowrap text-[11px] leading-3 text-gray-400 dark:text-dark-500">输入</div>
            <div class="mt-0.5 font-mono text-[12px] font-medium leading-5 tabular-nums text-gray-400 dark:text-dark-500" data-testid="price-official-input">{{ usd(official.input) }}</div>
          </div>
          <div class="rounded-md border border-gray-100 bg-white/70 px-1.5 py-1 dark:border-dark-700 dark:bg-dark-800/50">
            <div class="whitespace-nowrap text-[11px] leading-3 text-gray-400 dark:text-dark-500">缓存创建</div>
            <div class="mt-0.5 font-mono text-[12px] font-medium leading-4 tabular-nums text-gray-400 dark:text-dark-500" data-testid="price-official-cache-write">{{ usd(official.cacheWrite) }}</div>
          </div>
          <div class="rounded-md border border-gray-100 bg-white/70 px-1.5 py-1 dark:border-dark-700 dark:bg-dark-800/50">
            <div class="whitespace-nowrap text-[11px] leading-3 text-gray-400 dark:text-dark-500">缓存创建 12h</div>
            <div class="mt-0.5 font-mono text-[12px] font-medium leading-4 tabular-nums text-gray-400 dark:text-dark-500" data-testid="price-official-cache12h">{{ usd(official.cacheWrite12h) }}</div>
          </div>
          <div class="rounded-md border border-gray-100 bg-white/70 px-1.5 py-1 dark:border-dark-700 dark:bg-dark-800/50">
            <div class="whitespace-nowrap text-[11px] leading-3 text-gray-400 dark:text-dark-500">缓存输入</div>
            <div class="mt-0.5 font-mono text-[12px] font-medium leading-4 tabular-nums text-gray-400 dark:text-dark-500" data-testid="price-official-cache-read">{{ usd(official.cacheRead) }}</div>
          </div>
          <div class="col-span-2 rounded-md border border-gray-100 bg-white/70 px-1.5 py-1 dark:border-dark-700 dark:bg-dark-800/50">
            <div class="whitespace-nowrap text-[11px] leading-3 text-gray-400 dark:text-dark-500">输出</div>
            <div class="mt-0.5 font-mono text-[12px] font-medium leading-4 tabular-nums text-gray-400 dark:text-dark-500" data-testid="price-official-output">{{ usd(official.output) }}</div>
          </div>
        </div>
      </div>
      <!--
        分档输出（2026-12-10 主人要求：「卡片中的分档输出需要在下方的卡面中显示出来」）

        以前这里只有一枚「共 N 档 · 按上下文长度」的小胶囊，每一档多少钱只能鼠标悬停才看得到
        （截图里那段 `≤272K：输入 $0.10 / 输出 $0.50`）。手机上根本悬停不了，等于看不见。
        现在把每一档**直接列在卡面上**：一行一档，左边阈值、右边这一档的输入/输出实付价，
        与价格框同口径（per 1M tokens、已乘倍率），不再另算一套。

        为什么只在 ≥2 档时画：单档模型的阈值行（`≤1M`）是纯噪音，价格框里已经写着同一个数。
        数据由 priceTier.tierRows() 算好传进来（口径只有那一处，视图不自己乘倍率）。
      -->
      <div
        v-if="tierRows.length > 1"
        class="rounded-xl border border-gray-200/80 bg-gray-50/60 px-1.5 py-1 dark:border-dark-700 dark:bg-dark-900/40"
        data-testid="tier-rows"
      >
        <div class="px-0.5 pb-1 text-[11px] font-semibold leading-3 text-gray-500 dark:text-dark-400">
          {{ tierTitleLabel }}
        </div>
        <div
          v-for="row in tierRows"
          :key="row.label"
          class="flex items-baseline justify-between gap-2 px-0.5 py-[1px] font-mono text-[11px] leading-4 tabular-nums text-gray-600 dark:text-dark-300"
          data-testid="tier-row"
        >
          <span class="min-w-0 truncate text-gray-500 dark:text-dark-400">{{ row.label }}</span>
          <span class="shrink-0">
            <span class="text-[10px] text-gray-400 dark:text-dark-500">{{ tierInLabel }}</span>
            {{ usd(row.input) }}
            <span class="ml-1 text-[10px] text-gray-400 dark:text-dark-500">{{ tierOutLabel }}</span>
            <span class="font-semibold text-gray-900 dark:text-dark-50">{{ usd(row.output) }}</span>
          </span>
        </div>
      </div>
    </div>
    <!-- ⑥ 底部补充：Ultra Fast 倍率 + 也支持该模型的分组 -->
    <div v-if="ultraFastRatio || altGroups.length" class="flex flex-col gap-1 text-[11px] leading-4">
      <div v-if="ultraFastRatio" class="flex items-center gap-1 text-gray-400 dark:text-dark-500">
        <span>Ultra Fast 倍率：</span>
        <span class="font-mono font-semibold text-gray-600 dark:text-dark-300" data-testid="ultrafast-ratio">{{
          ultraFastRatio
        }}x</span>
      </div>
      <!--
        也支持该模型的分组（主人 2026-11-24 指名要的一行）。
        所以它比上面那几枚「共 N 档 / 分时价 / 计费方式」的小胶囊重一点：字号 10px → 11px、
        字重加中等，一眼能看出这排是「还能去哪买」。但**只用灰阶**，绝不允许盖过「本站售价」
        那个绿框 —— 价格才是这张卡的主角。
        规则的例外只有一种：这个模型**只被专属分组支持**（或者一个分组都没匹配上）时
        altGroups 是空数组，这一整块连标题都不出现。
        ⚠️ 注意它现在**包含卡片头部那个分组**（主人 2026-11-24 16:2x：
        「渠道这里只要不是专属的都填到里面」），所以「头部那一枚又重复出现一次」是有意为之，
        不是接错数据 —— codex 三个分组 = 3 枚，其余 6 家 = 1 枚。要改回「只列其他分组」，
        只动 vendorTabs.ts 里 supportingGroupChipsOf 那一处即可。
        数据来源见 vendorTabs.ts 的 chipsFor：**优先用后端在每个模型上带的 supporting_groups**
        （那里含只有账号、没挂渠道的月卡各档与「全部分组」，前端自己推不出来），
        字段缺失时回退到按分组出现记录推导。
      -->
      <div v-if="altGroups.length" class="flex flex-wrap items-center gap-1 text-[12px] leading-4">
        <span class="font-medium text-gray-500 dark:text-dark-400">也支持该模型的分组</span>
        <span
          v-for="(chip, index) in altGroups"
          :key="`${chip.name}-${index}`"
          class="inline-flex items-center gap-1 rounded-md border border-gray-200 bg-gray-50 px-1.5 py-[1px] font-medium text-gray-600 dark:border-dark-700 dark:bg-dark-700/40 dark:text-dark-300"
          :class="chip.subscription ? 'border-dashed dark:border-dark-600' : ''"
          data-testid="alt-group-chip"
          :data-subscription="chip.subscription ? 'true' : undefined"
        >
          <span>{{ chip.name }} · {{ formatRatio(chip.ratio) }}</span>
          <!--
            订阅型（月卡）通道必须和「按量打折」的分组一眼分开：月卡要先买套餐才能用，
            光看「月卡-引流-$10 · 1x」会让人以为充了钱就能按 1x 调用。
            克制的做法：**不引入新色相**（颜色已经全部留给健康档位和「本站售价」那个绿框），
            只加两条低调线索 —— 胶囊边框改成虚线 + 一个「月卡」小签。
          -->
          <span
            v-if="chip.subscription"
            class="rounded bg-white px-[3px] text-[9px] font-normal text-gray-500 dark:bg-dark-800 dark:text-dark-400"
            data-testid="alt-group-chip-subscription"
            >月卡</span
          >
        </span>
      </div>
    </div>
  </article>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import ModelHealthBar from './ModelHealthBar.vue'
import type { GroupChip, ModelHealthState, PriceTier } from './types'
import type { PlazaTierRow } from './priceTier'

// 价格默认全空：真实数据接上之前，没给价就显示「—」，绝不能再画成 $0（0 元会被读成「免费」）。
// ⚠️ 这几个默认值只能写字面量：defineProps 的默认值会被 Vue 提到 setup 外面单独求值，
//    引用本文件里声明的任何常量/函数都会让编译直接失败。
const props = withDefaults(
  defineProps<{
    /** 模型名，例如 gpt-6.2-astra */
    model: string
    /**
     * 左上角徽章文案（组件只负责在前面加一个 @）。
     *
     * ⚠️ 以前收的是「平台」（openai / anthropic），所以 6 个挂 openai 平台的厂商
     * 全都显示成 @openAI。2026-11-26 主人要求「别的模型这里的左上角应该显示对应的，
     * 而不是 openAI」之后，Pro 页改传**厂商名**（codex / Claude / DeepSeek / …）。
     * prop 名没改，是为了不牵动预览页与既有单测。
     */
    platform: string
    /** 分组名，例如 gpt系列 */
    groupName?: string
    /**
     * 倍率的**兜底值**，0.12 表示一成二。
     *
     * 卡片优先自己算「本站输入 ÷ 官方输入」（主人 2026-11-23 定死）；
     * 只有两边输入价拿不到（null / 0）时才显示这个传进来的值。
     */
    ratio?: number
    /** 本站售价 */
    ours?: PriceTier
    /** 官方售价 */
    official?: PriceTier
    /** 渠道健康档位 */
    health?: ModelHealthState
    /** 窗口内成功率 0~100，null = 没样本 */
    successRate?: number | null
    /** 右侧统计窗口文案，传空串就不显示 */
    healthWindowLabel?: string
    /**
     * 健不健康这一整行要不要画（分隔线 + 健康条）。
     * 广场页的渠道健康总开关关着时传 false：整行不画，也不写「未采集」。
     * 默认 true，预览页和既有用法一行都不用改。
     */
    showHealth?: boolean
    /** 健康条的悬停说明（渠道名/样本数），不传就用组件默认文案 */
    healthTooltip?: string
    /** 实付价一共几档（≥2 才显示「共 N 档」小胶囊）；0/1 = 不显示 */
    tierCount?: number
    /**
     * 每一档的实付单价（阈值 + 输入/输出），由 priceTier.tierRows() 算好传进来。
     *
     * 为什么让外面算：乘倍率、per token → per 1M 的口径只允许有一处（priceTier.ts），
     * 卡片自己再算一遍迟早和价格框对不上账。≥2 行时卡片会在价格框下面把它们全列出来
     * （主人 2026-12-10：「分档输出需要在下方的卡面中显示出来」）。
     * 不传 = 不画那一块（单档模型本来也没必要画）。
     */
    tierRows?: PlazaTierRow[]
    /**
     * 要不要画「官方售价」那个灰框。默认 true（文字模型的卡照旧上下两个框）。
     * 生图模型传 false：生图按张计价，官方 token 价放进来只会让人对着两个单位比价。
     */
    showOfficial?: boolean
    /**
     * 分档输出那一块的三个字。
     *
     * 为什么做成 props 而不是卡片里 useI18n：这张卡有 26 个单测直接 `mount(ModelPriceCard)`，
     * 不带 i18n 插件；卡片一旦依赖 useI18n，那 26 个用例会全部因为「没有 i18n 实例」报错 ——
     * 为一个三字标题把整套测试改一遍不值当。所以文案由调用方（Pro 页，本来就有 i18n）传进来，
     * 卡片只留中文默认值。
     */
    tierTitleLabel?: string
    tierInLabel?: string
    tierOutLabel?: string
    /** 多档的档位明细（阈值 + 各档单价），做小胶囊的 title */
    tierTooltip?: string
    /**
     * 非 token 计费的计费方式文案（如「按次计费」「按图片计费」）。
     * 传空串就不画 —— token 计费本来就没有「方式」这回事，画了是噪音。
     */
    billingLabel?: string
    /** 分时倍率文案（如「有分时价」），挂上就会多一枚胶囊 */
    timePricingLabel?: string
    /** 分时倍率的悬停明细（每一段的时段与倍率） */
    timePricingTooltip?: string
    /**
     * 逐次探测序列：一次探测一个字符，h = 成功，w = 降级，c = 失败
     * （后端 channel_health.probes，task-17 补的字段）。
     *
     * 这是健康行那排竖条的**唯一**数据源：不传 / 空数组 = 一根都不画。
     * 曾经按 probeCount + 档位「造」一排点，那是编数据，已删；
     * 预览页要示意效果，由预览页自己造好序列再传进来。
     */
    probes?: string[] | null
    /** 也支持该模型的分组 */
    altGroups?: GroupChip[]
    /** Ultra Fast 倍率，没有就不显示那一行 */
    ultraFastRatio?: number
    /**
     * 「本站售价」框右上角那行单位。
     *
     * token 计费固定「每 1M tokens」；生图卡传「每 次」——它那一格摆的是**每次实付**
     * （2026-12-12 主人：输入 = 实际的按次收费），单位还写 1M tokens 就是两套口径混着说。
     */
    priceUnitLabel?: string
    /**
     * 倍率要不要由卡片按「本站输入 ÷ 官方输入」自己算。
     *
     * 生图卡传 false：它的「输入」格摆的是每次实付（$0.0045 这种），官方那个数是
     * 官方 token 单价（$5 / 1M）——两者不同量纲，相除会得出 0.001x 这种假倍率。
     * 关掉推导就直接显示调用方传进来的 ratio（分组/模型级生效倍率）。
     */
    ratioFromPrices?: boolean
  }>(),
  {
    groupName: '',
    ratio: 1,
    ours: () => ({ input: null, cacheWrite: null, cacheWrite12h: null, cacheRead: null, output: null }),
    official: () => ({ input: null, cacheWrite: null, cacheWrite12h: null, cacheRead: null, output: null }),
    health: 'unknown',
    successRate: null,
    healthWindowLabel: '近 24 小时',
    showHealth: true,
    healthTooltip: '',
    tierCount: 0,
    tierRows: () => ([] as PlazaTierRow[]),
    tierTooltip: '',
    showOfficial: true,
    tierTitleLabel: '分档输出',
    tierInLabel: '入',
    tierOutLabel: '出',
    billingLabel: '',
    timePricingLabel: '',
    timePricingTooltip: '',
    // 逐次序列默认不传：null 表示「后端还没给这个字段」，健康行就空着（灰虚线框）。
    // 这里不能写 undefined —— withDefaults 会把 undefined 当成「默认值是函数式写法」，类型对不上。
    probes: null,
    altGroups: () => ([] as GroupChip[]),
    ultraFastRatio: undefined,
    priceUnitLabel: '每 1M tokens',
    ratioFromPrices: true
  }
)

/**
 * 价格显示。
 *
 * 三条规则是照着截图定死的：
 *  - 一律美元、每 1M tokens，所以只显示数字，单位写在模型名那一行说一次就够了；
 *  - **最多保留 4 位小数、末尾的 0 一律去掉**：截图里缓存创建有 0.2225、缓存输入有 0.0089
 *    这种四位数，按「两位小数」截会把 0.2225 写成 0.22 —— 客户会以为我们算错钱，
 *    所以宁可多留几位，也不能四舍五入掉有效数字；
 *  - 没给值显示「—」而不是 $0：0 元会被读成「免费」，比空着更危险。
 */
function usd(value: number | null | undefined): string {
  if (value === null || value === undefined || Number.isNaN(value)) return '—'
  if (value === 0) return '$0'
  const text = value.toFixed(4).replace(/0+$/, '').replace(/\.$/, '')
  return `$${text}`
}

/** 倍率：0.238 显示成 0.238x，不要变成 0.24x（那会让主人以为价格算错了）。 */
function formatRatio(value: number): string {
  // 最后一道防线：万一真拿到 NaN / Infinity（比如兜底的 ratio 本身就不对），
  // 界面上宁可显示「—」，也不能写出「NaNx」这种没人看得懂的东西。
  if (!Number.isFinite(value)) return '—'
  return `${Number(value.toFixed(3))}x`
}

/**
 * 本卡显示的倍率 = **本站输入价 ÷ 官方输入价**
 * （主人 2026-11-23 原话：「倍率是平台的输入除以官方输入算出来的」）。
 *
 * 为什么不再直接用外面传进来的 ratio：预览页 mock 里写死 0.12，
 * 可卡片框里摆的是 0.96 / 1.25 —— 除下来是 0.768。同一张卡上「倍率」和「价格」
 * 对不上账，客户会以为我们算错钱。所以：算得出来就以算出来的为准，
 * 跟传进来的那个值不一致时也以算出来的为准。
 *
 * 算不出来就退回 props.ratio 兜底，保证界面上永远不会出现 NaNx / Infinityx / 0x：
 *   - 两边输入价必须都是「正的有限数字」——null 是没数据，根本算不出；
 *   - 官方输入 0 会除出 Infinity；
 *   - 本站输入 0 写出来是「0x」，但 0 元输入价要么是数据没填、要么是我们白送，
 *     不管哪种，在倍率上写 0 都比留兜底值更容易被误读。
 */
const effectiveRatio = computed(() => {
  // 生图卡（ratioFromPrices=false）：输入格是「每次实付」，和官方 token 单价不同量纲，
  // 相除只会算出假倍率，所以直接用外面传进来的生效倍率。
  if (!props.ratioFromPrices) return props.ratio
  const oursInput = props.ours.input
  const officialInput = props.official.input
  if (typeof oursInput !== 'number' || !Number.isFinite(oursInput) || oursInput <= 0) return props.ratio
  if (typeof officialInput !== 'number' || !Number.isFinite(officialInput) || officialInput <= 0) {
    return props.ratio
  }
  return oursInput / officialInput
})

const ratioText = computed(() => formatRatio(effectiveRatio.value))

/*
 * 那排「探测点阵」已经不在这里了（2026-11-24 主人第二轮）：牌面从卡片顶部搬到了
 * 渠道健康行，并且改成竖着的长方形色条 —— 画法、颜色、条数全在 ModelHealthBar.vue 里，
 * 数据只来自 props.probes（真实逐次序列）。
 *
 * 这里刻意**不留**按 probeCount 造点的逻辑：卡片只在有真数据时才画，
 * 没有序列就由健康行留一条灰虚线空框。
 */
</script>