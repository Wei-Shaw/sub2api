export default {
  intelligenceCheck: {
    title: '智力检测',
    description: '让账号跑一次「鹈鹕骑自行车」绘图题，看看模型的真实智力水平。',
    subtitle: '已开启智力检测的账号各跑一次「鹈鹕骑自行车」绘图题，产出可直接预览的动态 HTML 作品。跑测只负责产出作品，通过与否由管理员人工评审；卡片数量等于已开启的账号数量，每张卡显示该账号最近一次的结果。',
    refresh: '刷新',
    runAll: '全部重跑',
    running: '跑测中…',
    rerun: '重跑',
    empty: '还没有账号。请先到「账号管理」添加账号。',
    noEnabledAccounts: '还没有账号启用智力检测。请到「账号管理」→ 编辑账号 → 智力检测，为账号打开开关。',
    previewNotice: '作品由 AI 生成，脚本在隔离沙箱中运行，可安全预览。',
    // 「源码」是把模型输出当纯文本来读：复制与下载拿到的就是库里那一串字节，不做任何改写。
    source: {
      tabPreview: '预览',
      tabSource: '源码',
      notice: '以下是模型原样输出的 HTML 源码，以纯文本展示，不会被执行。可复制或下载为 .html 文件。',
      copy: '复制',
      copied: '源码已复制到剪贴板',
      copyFailed: '复制失败，请手动选中源码再复制',
      download: '下载 .html',
      downloadFailed: '下载失败，请重试'
    },
    accountLabel: '账号 {index}',
    // 管理端 7 天竖线时间轴（左列日期 / 中间竖线圆点 / 右侧当天结果）。
    timeline: {
      today: '今天',
      emptyDay: '这天没有跑测记录',
      // 一星期的 7 个显示名分开写：不拼接、也不依赖浏览器语言，
      // 这样中文界面永远是「周三」，英文界面永远是「Wed」。
      weekdaySun: '周日',
      weekdayMon: '周一',
      weekdayTue: '周二',
      weekdayWed: '周三',
      weekdayThu: '周四',
      weekdayFri: '周五',
      weekdaySat: '周六'
    },
    badge: {
      pass: '智力通过',
      fail: '未通过',
      unknown: '待评审',
      runFailed: '执行失败',
      running: '跑测中',
      untested: '未跑测'
    },
    card: {
      noModel: '未记录模型',
      accountMeta: '#{id} · {model}',
      accountMetaWithEffort: '#{id} · {model} · {effort}',
      publicMetaWithEffort: '{model} · 智力等级 {effort}',
      detail: '{latency} · {time}',
      noArtifact: '暂无作品',
      pendingThumbnail: '作品加载中…',
      generating: '作品生成中…',
      untestedHint: '还没有跑测记录',
      approve: '通过',
      reject: '不通过',
      reviewHint: '待评审：请人工查看作品后判定',
      reviewed: '评审于 {time}',
      reviewedNoTime: '已完成评审',
      // 记录里的账号不在当前账号列表（已删或不在第一页）时，如实说清楚，不编名字。
      accountMissing: '账号 #{id}',
      sourceBytes: '代码 {bytes} 字节',
      // 失败原因（2026-12-12 主人：「出问题之后把报错发给管理员即可」）：
      // 以前卡片只有一个「执行失败」徽章，上游到底报了什么只有去库里翻。
      errorPrefix: '失败原因：',
      errorMore: '（截断，悬停看全文）'
    },
    // 后端 error_code → 人话。代码在 backend/internal/service/intelligence_check_types.go:33-42，
    // 认不出来的码原样显示，绝不吞掉（吞掉等于把唯一的排查线索弄丢）。
    errorCode: {
      PELICAN_TIMEOUT: '上游超时',
      PELICAN_STREAM_INCOMPLETE: '上游流式中断 / 返回错误',
      PELICAN_RESPONSE_TOO_LARGE: '作品超出大小上限',
      PELICAN_UNSUPPORTED_ACCOUNT: '该账号不支持这条跑测',
      PELICAN_NO_MODEL: '没有配置跑测模型',
      PELICAN_NO_HTML: '没拿到作品（无 HTML 或作品不完整）',
      PELICAN_INTERRUPTED: '跑测被中断'
    },
    reviewSubmitted: '已提交评审：{verdict}',
    reviewSubmittedSynced: '已提交评审：{verdict}（已联动账号状态）',
    error: {
      load: '加载智力检测数据失败',
      trigger: '提交跑测任务失败',
      review: '提交评审失败'
    }
  }
}
