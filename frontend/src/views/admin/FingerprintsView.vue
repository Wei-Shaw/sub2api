<script setup lang="ts">
import { computed, ref, onMounted, onUnmounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import Icon from '@/components/icons/Icon.vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import { apiClient } from '@/api/client'

type Sample = { Numbers: number[]; Extra?: boolean; Input?: string; Source: number; Origin?: string; At?: string }
type Key = { Model: string; Effort: string; Suite: string; Version: number }
type Entry = Key & { At: string; Count: number }
type Profile = Key & { Samples: Sample[] }
type Target = { ID: number; Name: string; Schedulable: boolean; Wait: number; Running: boolean }
type Distance = { JS: number; Wasserstein: number; Cosine: number; Lag: number }
type Result = Key & {
  Account: number
  PlanID?: number
  Attempt?: number
  Attempts?: number
  Decision?: string
  State: string
  Message: string
  Mode: string
  Sent: string
  Reported: string
  EffortReported: string
  Reasoning: number
  Output: number
  Excluded: number
  Usable: number
  Sample: Sample
  NumericUsable?: number
  Shape?: {
    MinCount: number
    MaxCount: number
    MinOutside: number
    MaxOutside: number
    WithExtra: number
    Unusual: boolean
  }
  Distance?: Distance
  Envelope?: Distance
}
type Log = { ID: number; At: string; Result: Result }
type View = {
  Prompt: string
  Suite: string
  Profiles: Entry[]
  Accounts: Target[]
  Plans?: Plan[]
  History: Log[]
}
const { t, locale } = useI18n()
const route = useRoute()
const path = '/admin/fingerprints'
const data = ref<View>({ Prompt: '', Suite: '', Profiles: [], Accounts: [], History: [] })
const model = ref(String(route.query.model || 'gpt-6.3-astra'))
const effort = ref('medium')
const account = ref(Number(route.query.account) || 0)
const source = ref(0)
const section = ref(route.query.account ? 'check' : 'library')
const text = ref('')
const task = ref<'capture' | 'verify'>('verify')
const times = ref(1)
const gap = ref(120)
const jobs = ref(new Map<number, { ctl: AbortController; status: string }>())
const busy = computed(() => jobs.value.has(account.value))
const now = ref(Date.now())
const readAt = ref(now.value)
const target = computed(() => data.value.Accounts.find((a) => a.ID === account.value))
function remaining(a?: Target) {
  return Math.max(0, (a?.Wait || 0) - Math.floor((now.value - readAt.value) / 1000))
}
const wait = computed(() => remaining(target.value))
const loading = ref(false)
const message = ref('')
const error = ref('')
const preview = ref<Profile>()
const picked = ref<Log>()
const selectedResult = computed(() => picked.value?.Result)
const filter = ref(false)
let timer: number
let refreshSeq = 0
const active = computed(() =>
  data.value.Profiles.filter(
    (e, i, all) => all.findIndex((x) => x.Model === e.Model && x.Effort === e.Effort) === i
  )
)
const versions = computed(() =>
  data.value.Profiles.filter((x) => x.Model === model.value.trim() && x.Effort === effort.value)
)
const latest = computed(() => versions.value[0] as Entry | undefined)
const history = computed(() =>
  data.value.History.filter((x) => !filter.value || x.Result.Account === account.value)
)
const states = computed<Record<string, string>>(() => ({
  unknown: t('admin.fingerprints.unknown'),
  error: t('admin.fingerprints.error'),
  collected: t('admin.fingerprints.collected'),
  consistent: t('admin.fingerprints.consistent'),
  shift: t('admin.fingerprints.shift'),
  review: t('admin.fingerprints.review'),
  conflict: t('admin.fingerprints.conflict'),
  mapping: t('admin.fingerprints.mapping'),
  limited: t('admin.fingerprints.limited'),
  cancelled: t('admin.fingerprints.cancelled')
}))
const metrics = computed<[keyof Distance, string][]>(() => [
  ['JS', t('admin.fingerprints.js')],
  ['Wasserstein', t('admin.fingerprints.wasserstein')],
  ['Cosine', t('admin.fingerprints.cosine')],
  ['Lag', t('admin.fingerprints.lag')]
])
type Plan = Key & {
  ID: number
  Generation: number
  Account: number
  Hours: number
  Attempts: number
  Completed: number
  Threshold: number
  Enabled: boolean
  Note: string
  Streak: number
  Last?: string
  Next: string
}
const hours = ref(24)
const autoPause = ref(false)
const threshold = ref(1)
const tabs = [
  ['library', 'database'],
  ['check', 'beaker'],
  ['schedules', 'clock'],
  ['history', 'document']
] as const
const numberCount = computed(() => {
  const tokens = text.value.replace(/[０-９＋－．]/g, (c) => String.fromCharCode(c.charCodeAt(0) - 0xfee0))
    .match(/[+-]?(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?/g)
  return tokens?.filter((v) => /^[+-]?[0-9]+$/.test(v) && Number.isSafeInteger(Number(v))).length || 0
})
function sampleSummary(sample: Sample) {
  return t('admin.fingerprints.summary', {
    count: sample.Numbers?.length || 0,
    outside: sample.Numbers?.filter((n) => n < 1 || n > 355).length || 0
  }) + (sample.Extra ? ' · ' + t('admin.fingerprints.extra') : '')
}
function span(low: number, high: number) {
  return low === high ? String(low) : low + '–' + high
}
const planMin = computed(() => (autoPause.value ? 10 : 5))
function policy(n: number) {
  return n === 0
    ? t('admin.fingerprints.monitor')
    : n === 1
      ? t('admin.fingerprints.single')
      : t('admin.fingerprints.after', { n })
}
function resetPolicy() {
  autoPause.value = false
  threshold.value = 1
}
function newProfile() {
  model.value = ''
  resetPlanInput()
  section.value = 'library'
}
function selectProfile(e: Event) {
  const p = active.value[Number((e.target as HTMLSelectElement).value)]
  if (p) choose(p)
  else newProfile()
}
function viewVersion(e: Entry) {
  void attempt(async () => {
    preview.value = await get(e)
  })
}
function shortDate(value: string) {
  if (!value) return '—'
  return new Date(value).toLocaleString(locale.value, {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false
  })
}
const editingPlan = ref<Plan>()
const planAccount = ref(0)
const attempts = ref(1)
const planChoice = ref('')
function profileID(p: Key) {
  return p.Model + '|' + p.Effort
}
const planProfile = computed(() => active.value.find((p) => profileID(p) === planChoice.value))
const duplicatePlan = computed(() =>
  data.value.Plans?.find(
    (p) =>
      p.ID !== editingPlan.value?.ID && p.Account === planAccount.value && profileID(p) === planChoice.value
  )
)
function clearPlan() {
  editingPlan.value = undefined
  planAccount.value = data.value.Accounts.find((a) => a.Schedulable)?.ID || 0
  planChoice.value = ''
  hours.value = 24
  attempts.value = 1
  resetPolicy()
}
function editPlan(p: Plan) {
  editingPlan.value = p
  planChoice.value = profileID(p)
  planAccount.value = p.Account
  hours.value = p.Hours
  attempts.value = p.Attempts
  autoPause.value = p.Threshold > 0
  threshold.value = p.Threshold || 1
  section.value = 'schedules'
  message.value = error.value = ''
  document.querySelector('.fp')?.scrollIntoView({ block: 'start', behavior: 'smooth' })
}
function planAction(action: 'save' | 'pause' | 'delete', p?: Plan) {
  void attempt(async () => {
    const savePlan = action === 'save'
    const key = planProfile.value
    if (savePlan && (!key || duplicatePlan.value)) throw Error(t('admin.fingerprints.invalidPlan'))
    if (savePlan && (!Number.isInteger(attempts.value) || attempts.value < 1 || attempts.value > 10))
      throw Error(t('admin.fingerprints.invalidCount'))
    const target = savePlan ? planAccount.value : p!.Account
    const limit = autoPause.value ? threshold.value : 0
    let confirmText =
      name(target) + ' · ' + (savePlan ? key!.Model : p!.Model) + ' / ' + (savePlan ? key!.Effort : p!.Effort)
    if (savePlan) {
      if (!Number.isInteger(hours.value) || hours.value < 1 || hours.value > 168)
        throw Error(t('admin.fingerprints.invalidHours'))
      confirmText +=
        ' · v' +
        key!.Version +
        '\n' +
        t('admin.fingerprints.planConfirm', { hours: hours.value, n: attempts.value })
      confirmText += limit
        ? '\n' + policy(limit) + t('admin.fingerprints.pauseConfirm')
        : '\n' + t('admin.fingerprints.monitorConfirm')
    } else {
      confirmText +=
        '\n' +
        t('admin.fingerprints.planChange', {
          action: action === 'pause' ? t('admin.fingerprints.pause') : t('admin.fingerprints.delete')
        })
    }
    if (!window.confirm(confirmText)) return
    const identity = { Action: action, ID: p?.ID || 0, Generation: p?.Generation || 0 }
    await apiClient.post(
      path + '/schedule',
      savePlan
        ? {
            ...identity,
            Model: key!.Model,
            Effort: key!.Effort,
            Suite: key!.Suite,
            Version: key!.Version,
            Account: target,
            Hours: hours.value,
            Attempts: attempts.value,
            Threshold: limit
          }
        : identity
    )
    message.value = savePlan
      ? t('admin.fingerprints.enabledMsg')
      : action === 'pause'
        ? t('admin.fingerprints.pausedMsg')
        : t('admin.fingerprints.removedMsg')
    if (savePlan || p?.ID === editingPlan.value?.ID) clearPlan()
    await refresh()
  })
}
function name(id: number) {
  return id
    ? data.value.Accounts.find((x) => x.ID === id)?.Name || t('admin.fingerprints.account') + ' #' + id
    : t('admin.fingerprints.external')
}
function date(v?: string) {
  return v ? new Date(v).toLocaleString(locale.value, { hour12: false }) : t('admin.fingerprints.noDate')
}
function resetPlanInput() {
  preview.value = undefined
}
function choose(e: Key) {
  model.value = e.Model
  effort.value = e.Effort
  preview.value = undefined
  text.value = ''
}
function failure(e: unknown) {
  error.value = (e as Error)?.message || t('admin.fingerprints.failure')
}
async function attempt(action: () => Promise<void>) {
  if (loading.value) return
  message.value = error.value = ''
  loading.value = true
  try {
    await action()
  } catch (e) {
    failure(e)
  } finally {
    loading.value = false
  }
}
async function refresh() {
  const seq = ++refreshSeq
  const next = (await apiClient.get<View>(path)).data
  if (seq !== refreshSeq) return
  data.value = next
  now.value = readAt.value = Date.now()
  if (!account.value) account.value = data.value.Accounts[0]?.ID || 0
  if (!planAccount.value) planAccount.value = data.value.Accounts.find((a) => a.Schedulable)?.ID || 0
  if (!editingPlan.value && !planChoice.value && active.value.length === 1)
    planChoice.value = profileID(active.value[0])
}
async function init() {
  await refresh()
  if (!route.query.model && active.value.length && !latest.value) choose(active.value[0])
}
function current(): Key {
  return {
    Model: model.value.trim(),
    Effort: effort.value,
    Suite: data.value.Suite,
    Version: latest.value?.Version || 0
  }
}
async function get(key: Key): Promise<Profile> {
  if (!key.Version) return { ...key, Samples: [] }
  return (
    await apiClient.get<Profile>(path + '/profile', {
      params: { model: key.Model, effort: key.Effort, version: key.Version }
    })
  ).data
}
async function save(p: Profile) {
  const result = (await apiClient.post<Profile>(path + '/profile', p)).data
  preview.value = result
  model.value = result.Model
  effort.value = result.Effort
  text.value = ''
  message.value = t('admin.fingerprints.saved', { v: result.Version, n: result.Samples.length })
  await refresh()
}
function append(items: Sample[], key: Key = current()) {
  return attempt(async () => {
    if (!items.length) throw Error(t('admin.fingerprints.noSamples'))
    if (
      !window.confirm(
        t('admin.fingerprints.trust', { n: items.length, model: key.Model, effort: key.Effort })
      )
    )
      return
    const p = await get(key)
    p.Samples.push(...items)
    await save(p)
    section.value = 'library'
  })
}
async function copyProbe() {
  await navigator.clipboard.writeText(data.value.Prompt)
  message.value = t('admin.fingerprints.copied')
}
function manual() {
  const input = text.value.trim()
  if (!input || new TextEncoder().encode(input).length > 16384) {
    error.value = t('admin.fingerprints.invalid')
    return
  }
  void append([{ Numbers: [], Source: source.value, Input: input }])
}
async function importFile(event: Event) {
  const el = event.target as HTMLInputElement
  const file = el.files?.[0]
  el.value = ''
  if (!file) return
  try {
    if (file.size > 1024 * 1024) throw Error(t('admin.fingerprints.sizeLimit'))
    const obj = JSON.parse(await file.text())
    if (
      obj.Suite !== data.value.Suite ||
      !Array.isArray(obj.Samples) ||
      typeof obj.Model !== 'string' ||
      typeof obj.Effort !== 'string'
    )
      throw Error(t('admin.fingerprints.invalidFile'))
    if (
      !window.confirm(
        t('admin.fingerprints.importConfirm', { model: obj.Model, effort: obj.Effort, n: obj.Samples.length })
      )
    )
      return
    choose(obj)
    await attempt(async () => {
      const key = current()
      const p = await get(key)
      p.Samples.push(...obj.Samples)
      await save(p)
    })
  } catch (e) {
    failure(e)
  }
}
function download(p: Profile) {
  const u = URL.createObjectURL(new Blob([JSON.stringify(p)], { type: 'application/json' }))
  const link = document.createElement('a')
  link.href = u
  link.download = p.Model + '-' + p.Effort + '-v' + p.Version + '.json'
  link.click()
  setTimeout(() => URL.revokeObjectURL(u), 2000)
}
function revise(p: Profile, remove = -1) {
  void attempt(async () => {
    if (
      !window.confirm(
        remove < 0 ? t('admin.fingerprints.restorePrompt') : t('admin.fingerprints.removePrompt')
      )
    )
      return
    await save({
      ...p,
      Version: latest.value?.Version || 0,
      Samples: p.Samples.filter((_, i) => i !== remove)
    })
  })
}
function approve(r: Result) {
  choose(r)
  void append([r.Sample])
}
function openCapture() {
  section.value = 'check'
  task.value = 'capture'
}
async function run() {
  if (!account.value || !latest.value || wait.value || busy.value || loading.value) return
  const key = current(),
    id = account.value,
    mode = task.value,
    total = times.value
  const interval = Math.max(120, Math.min(3600, Math.floor(Number(gap.value) || 120)))
  if (
    !window.confirm(
      name(id) + ' · ' + key.Model + ' / ' + key.Effort + '\n' + t('admin.fingerprints.run', { n: total })
    )
  )
    return
  picked.value = undefined
  error.value = message.value = ''
  const ctl = new AbortController()
  jobs.value.set(id, { ctl, status: '' })
  const job = jobs.value.get(id)!
  try {
    for (let i = 0; i < total; i++) {
      ctl.signal.throwIfAborted()
      job.status = t('admin.fingerprints.waiting', { i: i + 1, total })
      const log = (
        await apiClient.post<Log>(
          path + '/probe',
          { ...key, Mode: mode, Account: id },
          { timeout: 200000, signal: ctl.signal }
        )
      ).data
      if (id === account.value && section.value === 'check') picked.value = log
      await refresh()
      const r = log.Result
      if (
        !['collected', 'consistent', 'shift', 'review', 'unknown'].includes(r.State) ||
        (!r.Sample.Numbers?.length && !r.Sample.Extra)
      )
        break
      if (i + 1 < total) {
        const until = Date.now() + Math.max(interval, remaining(data.value.Accounts.find((a) => a.ID === id))) * 1000
        while (Date.now() < until) {
          ctl.signal.throwIfAborted()
          job.status = t('admin.fingerprints.countdown', {
            i: i + 1,
            total,
            n: Math.ceil((until - Date.now()) / 1000)
          })
          await new Promise((resolve) => setTimeout(resolve, 1000))
        }
      }
    }
  } catch (e) {
    if (ctl.signal.aborted) message.value = t('admin.fingerprints.cancelledRest')
    else failure(e)
    try {
      await refresh()
    } catch {
      /* keep original error */
    }
  } finally {
    jobs.value.delete(id)
  }
}
onMounted(() => {
  void attempt(init)
  timer = window.setInterval(() => {
    now.value = Date.now()
    if (target.value?.Running && !busy.value && !loading.value && now.value - readAt.value >= 10000) {
      void attempt(refresh)
    }
  }, 1000)
})
onUnmounted(() => {
  for (const job of jobs.value.values()) job.ctl.abort()
  clearInterval(timer)
})
</script>

<template>
  <AppLayout>
    <main class="fp mx-auto w-full max-w-6xl space-y-4 text-sm text-gray-800 dark:text-gray-100">
      <header class="bar topbar">
        <nav :aria-label="t('admin.fingerprints.title')">
          <button
            v-for="[tab, icon] in tabs"
            :key="tab"
            :aria-pressed="section === tab"
            @click="section = tab"
          >
            <Icon :name="icon" size="sm" aria-hidden="true" />{{ t('admin.fingerprints.' + tab) }}
          </button>
        </nav>
        <button
          class="btn btn-secondary refresh"
          :aria-label="t('admin.fingerprints.refresh')"
          :title="t('admin.fingerprints.refresh')"
          :disabled="loading"
          @click="attempt(refresh)"
        >
          <Icon name="refresh" size="sm" :class="{ 'animate-spin': loading }" /><span>{{
            t('admin.fingerprints.refresh')
          }}</span>
        </button>
      </header>
      <div v-if="error" role="alert" class="notice danger">{{ error }}</div>
      <div v-if="message && !error" role="status" class="notice">
        <Icon name="checkCircle" size="sm" />{{ message }}
      </div>
      <div v-for="[id, job] in jobs" :key="id" class="card bar p-3">
        <strong>{{ name(id) }} · {{ job.status }}</strong>
        <button class="btn btn-secondary" @click="job.ctl.abort()">
          {{ t('admin.fingerprints.cancel') }}
        </button>
      </div>
      <fieldset :disabled="loading" class="min-w-0 space-y-4">
        <section v-show="section === 'library' || section === 'check'" class="card profile space-y-4 p-5">
          <div class="bar">
            <div class="heading">
              <span class="mark" aria-hidden="true">
                <svg
                  viewBox="0 0 32 32"
                  width="29"
                  height="29"
                  fill="none"
                  stroke="currentColor"
                  stroke-width="1.8"
                  stroke-linecap="round"
                >
                  <path
                    d="M6 7a14 14 0 0 1 20 0M3 16a13 11 0 0 1 26 0m-26 4c1 3 3 4 5 6M6.6 16c0-10 18.8-10 18.8 0 0 2 .8 4 2.4 5M6.8 19c1 4 4.3 8 7 10M12 22c-6-12 10-13 10-6 0 4 2 7 4 8M14 25c1.1 1.4 3 3 5 4M16 16c0 4 2.5 9 7 11M19 19c0 1.5.8 2.9 1.4 3.5"
                  />
                </svg>
              </span>
              <div>
                <h2>{{ latest ? t('admin.fingerprints.current') : t('admin.fingerprints.create') }}</h2>
                <small v-if="latest"
                  >v{{ latest.Version }} · {{ t('admin.fingerprints.samples', { n: latest.Count }) }}</small
                >
                <small v-else>Numeric V1</small>
              </div>
            </div>
            <div class="actions" v-if="section === 'library'">
              <button v-if="latest" class="link" @click="newProfile">
                <Icon name="plus" size="sm" />{{ t('admin.fingerprints.new') }}
              </button>
              <label class="btn btn-secondary cursor-pointer"
                ><Icon name="upload" size="sm" />{{ t('admin.fingerprints.importJson')
                }}<input type="file" class="sr-only" accept=".json" @change="importFile"
              /></label>
              <button
                v-if="latest"
                class="btn btn-secondary"
                @click="attempt(async () => download(await get(current())))"
              >
                <Icon name="download" size="sm" />{{ t('admin.fingerprints.exportJson') }}
              </button>
              <button
                v-else
                class="btn btn-primary"
                :disabled="!model.trim() || !data.Suite"
                @click="attempt(() => save({ ...current(), Samples: [] }))"
              >
                {{ t('admin.fingerprints.empty') }}
              </button>
            </div>
            <button v-else-if="!latest" class="link" @click="section = 'library'">
              {{ t('admin.fingerprints.goLibrary') }} <Icon name="arrowRight" size="sm" />
            </button>
            <small v-else>{{ date(latest.At) }}</small>
          </div>
          <div class="profile-fields">
            <label
              >{{ t('admin.fingerprints.profile')
              }}<select
                class="input"
                :value="active.findIndex((e) => e.Model === model.trim() && e.Effort === effort)"
                @change="selectProfile"
              >
                <option :value="-1">{{ t('admin.fingerprints.create') }}</option>
                <option v-for="(e, i) in active" :key="i" :value="i">{{ e.Model }} · {{ e.Effort }}</option>
              </select></label
            >
            <label
              >{{ t('admin.fingerprints.model')
              }}<input v-model="model" class="input" placeholder="gpt-6.3-astra" @input="resetPlanInput"
            /></label>
            <label
              >{{ t('admin.fingerprints.effort')
              }}<select v-model="effort" class="input" @change="resetPlanInput">
                <option v-for="opt in ['low', 'medium', 'high', 'xhigh', 'max', 'persistent']" :key="opt">
                  {{ opt }}
                </option>
              </select></label
            >
          </div>
        </section>
        <div v-if="section === 'library'" class="layout">
          <section class="card space-y-4 p-5">
            <div class="bar">
              <h2><Icon name="edit" size="md" />{{ t('admin.fingerprints.manual') }}</h2>
              <button class="link" @click="openCapture">
                {{ t('admin.fingerprints.fromAccount') }} <Icon name="arrowRight" size="sm" />
              </button>
            </div>
            <label class="block"
              >{{ t('admin.fingerprints.source')
              }}<select v-model="source" class="input">
                <option :value="0">{{ t('admin.fingerprints.independent') }}</option>
                <option v-for="a in data.Accounts" :key="a.ID" :value="a.ID">
                  {{ a.Name }} · #{{ a.ID }}
                </option>
              </select></label
            >
            <div class="probe">
              <div class="bar">
                <details class="min-w-0 flex-1">
                  <summary>{{ t('admin.fingerprints.showPrompt') }}</summary>
                  <p class="mt-3 select-all">{{ data.Prompt }}</p>
                </details>
                <button class="link" @click="attempt(copyProbe)">
                  <Icon name="copy" size="sm" />{{ t('admin.fingerprints.copy') }}
                </button>
              </div>
            </div>
            <div class="sequence">
              <textarea
                v-model="text"
                class="input w-full"
                rows="4"
                :aria-label="t('admin.fingerprints.sequence')"
                :placeholder="t('admin.fingerprints.placeholder')"
              />
              <div class="track"><span :style="{ width: Math.min(100, numberCount / 3.28) + '%' }" /></div>
            </div>
            <div class="bar">
              <span class="count"
                ><b>{{ numberCount }}</b> / 328</span
              >
              <button class="btn btn-primary" :disabled="!text.trim() || !model.trim()" @click="manual">
                <Icon name="check" size="sm" />{{ t('admin.fingerprints.save') }}
              </button>
            </div>
          </section>
          <section class="card space-y-4 p-5">
            <div class="bar">
              <h2><Icon name="clock" />{{ t('admin.fingerprints.versions') }}</h2>
              <small>{{ t('admin.fingerprints.revisionCount', { n: versions.length }) }}</small>
            </div>
            <div v-if="!versions.length" class="empty">
              <Icon name="database" size="xl" />{{ t('admin.fingerprints.noVersions') }}
            </div>
            <div v-else class="max-h-56 overflow-auto">
              <div
                v-for="e in versions"
                :key="e.Version"
                class="bar revision"
                :class="{ current: e.Version === latest?.Version }"
              >
                <div class="heading">
                  <strong class="rev">v{{ e.Version }}</strong>
                  <div>
                    <b>{{ t('admin.fingerprints.samples', { n: e.Count }) }}</b>
                    <small v-if="e.Version === latest?.Version" class="now">{{
                      t('admin.fingerprints.active')
                    }}</small>
                    <small class="block">{{ date(e.At) }}</small>
                  </div>
                </div>
                <button class="link" @click="viewVersion(e)">
                  {{ t('admin.fingerprints.view') }} <Icon name="chevronRight" size="xs" />
                </button>
              </div>
            </div>
            <template v-if="preview && preview.Model === model.trim() && preview.Effort === effort">
              <div class="bar line">
                <b>v{{ preview.Version }}</b
                ><button class="link" @click="download(preview)">
                  {{ t('admin.fingerprints.exportVersion') }}
                </button>
                <button v-if="preview.Version !== latest?.Version" class="link" @click="revise(preview)">
                  {{ t('admin.fingerprints.restore') }}
                </button>
              </div>
              <div v-if="!preview.Samples.length" class="empty">
                <Icon name="inbox" size="xl" />{{ t('admin.fingerprints.none') }}
              </div>
              <details v-for="(s, i) in preview.Samples" :key="i">
                <summary>
                  {{ name(s.Source) }} · {{ shortDate(s.At || '') }} ·
                  {{ sampleSummary(s) }}
                </summary>
                <p v-if="s.Numbers?.length" class="max-h-36 overflow-auto">{{ s.Numbers.join(' ') }}</p>
                <button v-if="preview.Version === latest?.Version" class="link" @click="revise(preview, i)">
                  {{ t('admin.fingerprints.remove') }}
                </button>
              </details>
            </template>
            <div v-else-if="latest && !latest.Count" class="empty">
              <Icon name="inbox" size="xl" />{{ t('admin.fingerprints.none') }}
            </div>
          </section>
        </div>
        <section v-if="section === 'check'" class="card space-y-4 p-5">
          <div class="bar">
            <h2><Icon name="beaker" />{{ t('admin.fingerprints.manualCheck') }}</h2>
            <span v-if="target?.Running">{{ t('admin.fingerprints.inProgress') }}</span>
            <span v-else-if="wait">{{ t('admin.fingerprints.cooldown', { n: wait }) }}</span>
          </div>
          <div class="grid gap-4 sm:grid-cols-2">
            <label
              >{{ t('admin.fingerprints.task')
              }}<select v-model="task" class="input">
                <option value="verify">{{ t('admin.fingerprints.verify') }}</option>
                <option value="capture">{{ t('admin.fingerprints.capture') }}</option>
              </select></label
            >
            <label
              >{{ t('admin.fingerprints.upstream')
              }}<select v-model="account" class="input">
                <option v-for="a in data.Accounts" :key="a.ID" :value="a.ID">
                  {{ a.Name }} · #{{ a.ID }} {{ a.Schedulable ? '' : t('admin.fingerprints.notScheduled') }}
                </option>
              </select></label
            >
            <label
              >{{ t('admin.fingerprints.requests')
              }}<select v-model="times" class="input">
                <option v-for="n in [1, 3, 5, 10]" :key="n" :value="n">
                  {{ n }}{{ t('admin.fingerprints.unit') }}
                </option>
              </select></label
            >
            <label
              >{{ t('admin.fingerprints.gap')
              }}<input
                v-model.number="gap"
                :disabled="times === 1"
                class="input"
                type="number"
                min="120"
                max="3600"
            /></label>
          </div>

          <div class="bar line">
            <small
              >{{
                task === 'capture'
                  ? t('admin.fingerprints.reviewNeeded')
                  : latest && latest.Count < 2
                    ? t('admin.fingerprints.needTwo')
                    : t('admin.fingerprints.exclude')
              }}{{ times > 1 ? t('admin.fingerprints.keepOpen') : '' }}</small
            >
            <button
              class="btn btn-primary"
              :disabled="
                !latest ||
                (task === 'verify' && latest.Count < 2) ||
                !data.Accounts.some((a) => a.ID === account) ||
                busy || !!wait
              "
              @click="run"
            >
              <Icon name="play" size="sm" />{{
                task === 'capture' ? t('admin.fingerprints.startCapture') : t('admin.fingerprints.startCheck')
              }}
              · {{ times }}{{ t('admin.fingerprints.unit') }}
            </button>
          </div>
        </section>

        <section v-if="section === 'schedules'" class="layout">
          <div class="card space-y-4 p-5">
            <div class="bar">
              <h2>
                <Icon name="calendar" />{{
                  editingPlan
                    ? t('admin.fingerprints.edit') + ' #' + editingPlan.ID
                    : t('admin.fingerprints.newPlan')
                }}
              </h2>
              <button v-if="editingPlan" class="link" @click="clearPlan">
                {{ t('admin.fingerprints.cancelEdit') }}
              </button>
            </div>
            <label class="block"
              >{{ t('admin.fingerprints.target') }}
              <select v-model="planAccount" :disabled="!!editingPlan" class="input" @change="resetPolicy">
                <option :value="0" disabled>{{ t('admin.fingerprints.selectAccount') }}</option>
                <option v-for="a in data.Accounts" :key="a.ID" :value="a.ID" :disabled="!a.Schedulable">
                  {{ a.Name }} · #{{ a.ID }}{{ a.Schedulable ? '' : t('admin.fingerprints.unavailable') }}
                </option>
              </select>
            </label>
            <label class="block"
              >{{ t('admin.fingerprints.planProfile') }}
              <select v-model="planChoice" class="input" @change="resetPolicy">
                <option value="" disabled>{{ t('admin.fingerprints.selectProfile') }}</option>
                <option v-for="e in active" :key="profileID(e)" :value="profileID(e)">
                  {{ e.Model }} · {{ e.Effort }} · v{{ e.Version }} ({{ e.Count }})
                </option>
              </select>
            </label>
            <div v-if="duplicatePlan" class="notice">
              {{ t('admin.fingerprints.duplicate')
              }}<button class="link" @click="editPlan(duplicatePlan)">
                {{ t('admin.fingerprints.edit') }} #{{ duplicatePlan.ID }}
              </button>
            </div>
            <div v-else-if="!active.length" class="notice">
              <button class="link" @click="section = 'library'">
                {{ t('admin.fingerprints.goLibrary') }}
              </button>
            </div>
            <div class="pair">
              <label
                >{{ t('admin.fingerprints.hours')
                }}<input v-model.number="hours" class="input" type="number" min="1" max="168" step="1"
              /></label>
              <label
                >{{ t('admin.fingerprints.attempts')
                }}<select v-model="attempts" class="input">
                  <option v-for="n in 10" :key="n" :value="n">
                    {{ n }}{{ t('admin.fingerprints.unit') }}
                  </option>
                </select></label
              >
            </div>
            <small v-if="attempts > 1" class="block">{{ t('admin.fingerprints.sequential') }}</small>
            <div class="policy space-y-3">
              <label class="bar cursor-pointer">
                <span class="heading"
                  ><Icon name="shield" size="sm" />{{ t('admin.fingerprints.pauseToggle') }}</span
                >
                <input type="checkbox" class="toggle" v-model="autoPause" />
              </label>
              <template v-if="autoPause">
                <div class="bar">
                  <span>{{ t('admin.fingerprints.shifts') }}</span><small>{{ policy(threshold) }}</small>
                </div>
                <div class="limits" role="group" :aria-label="t('admin.fingerprints.threshold')">
                  <button
                    v-for="n in [1, 2, 3, 4, 5]"
                    :key="n"
                    :aria-pressed="threshold === n"
                    @click="threshold = n"
                  >
                    {{ n }}{{ t('admin.fingerprints.unit') }}
                  </button>
                </div>
                <p class="warning">
                  <Icon name="exclamationTriangle" size="sm" />{{ t('admin.fingerprints.scope') }}
                </p>
              </template>
              <small v-else class="block">{{ t('admin.fingerprints.recordOnly') }}</small>
            </div>
            <div class="bar">
              <small>{{
                (planProfile?.Count || 0) < planMin
                  ? t('admin.fingerprints.required', { n: planMin })
                  : t('admin.fingerprints.upTo', { n: attempts })
              }}</small>
              <button
                class="btn btn-primary"
                :disabled="
                  !planProfile ||
                  !!duplicatePlan ||
                  planProfile.Count < planMin ||
                  !data.Accounts.some((a) => a.ID === planAccount && a.Schedulable)
                "
                @click="planAction('save', editingPlan)"
              >
                <Icon name="check" size="sm" />{{
                  editingPlan ? t('admin.fingerprints.update') : t('admin.fingerprints.enable')
                }}
              </button>
            </div>
          </div>
          <div class="card space-y-4 p-5">
            <div class="bar">
              <h2><Icon name="clock" />{{ t('admin.fingerprints.allPlans') }}</h2>
              <small>{{ data.Plans?.length || 0 }}</small>
            </div>
            <div v-if="!data.Plans?.length" class="empty">
              <Icon name="calendar" size="xl" />{{ t('admin.fingerprints.noPlans') }}
            </div>
            <article v-for="p in data.Plans" :key="p.ID" class="line space-y-2">
              <div class="bar">
                <strong>#{{ p.ID }} · {{ name(p.Account) }}</strong
                ><span class="verdict" :data-state="p.Enabled ? 'consistent' : 'unknown'">{{
                  p.Enabled ? t('admin.fingerprints.enabled') : t('admin.fingerprints.paused')
                }}</span>
              </div>
              <p>{{ p.Model }} · {{ p.Effort }} · v{{ p.Version }}</p>
              <p>
                {{ t('admin.fingerprints.cadence', { hours: p.Hours, n: p.Attempts }) }} ·
                {{ policy(p.Threshold)
                }}<span v-if="p.Streak"> · {{ t('admin.fingerprints.streak', { n: p.Streak }) }}</span>
              </p>
              <small
                >{{ t('admin.fingerprints.last') }} {{ p.Last ? shortDate(p.Last) : '—' }}
                {{ t('admin.fingerprints.next') }} {{ p.Enabled ? shortDate(p.Next) : '—' }}</small
              >
              <p v-if="p.Completed && p.Enabled" class="notice">
                {{ t('admin.fingerprints.progress', { i: p.Completed, n: p.Attempts }) }}
              </p>
              <p v-if="p.Note" class="probe">{{ p.Note }}</p>
              <div class="flex flex-wrap gap-5">
                <button class="link" @click="editPlan(p)">
                  {{ p.Enabled ? t('admin.fingerprints.edit') : t('admin.fingerprints.configure') }}
                </button>
                <button v-if="p.Enabled" class="link" @click="planAction('pause', p)">
                  {{ t('admin.fingerprints.pause') }}
                </button>
                <button class="text-red-600 dark:text-red-400" @click="planAction('delete', p)">
                  {{ t('admin.fingerprints.delete') }}
                </button>
              </div>
            </article>
          </div>
        </section>
        <section v-if="section === 'history'" class="card space-y-3 p-5">
          <div class="bar">
            <h2>
              <Icon name="document" />{{ t('admin.fingerprints.history') }}
              <small>{{ t('admin.fingerprints.recent') }}</small>
            </h2>
            <label
              ><input v-model="filter" type="checkbox" /> {{ t('admin.fingerprints.only') }}
              {{ name(account) }}</label
            >
          </div>
          <div v-if="!history.length" class="empty">
            <Icon name="inbox" size="xl" />{{ t('admin.fingerprints.noHistory') }}
          </div>
          <div v-else class="max-h-80 overflow-auto">
            <table class="w-full whitespace-nowrap text-left">
              <thead>
                <tr>
                  <th>{{ t('admin.fingerprints.account') }}</th>
                  <th>{{ t('admin.fingerprints.profile') }}</th>
                  <th>{{ t('admin.fingerprints.result') }}</th>
                  <th>{{ t('admin.fingerprints.time') }}</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="log in history" :key="log.ID" class="line">
                  <td>
                    {{ name(log.Result.Account) }}
                    <small v-if="log.Result.PlanID"
                      >· {{ t('admin.fingerprints.scheduled') }}{{ log.Result.PlanID
                      }}<span v-if="(log.Result.Attempts || 0) > 1">
                        · {{ log.Result.Attempt }}/{{ log.Result.Attempts }}</span
                      ></small
                    >
                  </td>
                  <td>{{ log.Result.Model }} · {{ log.Result.Effort }} · v{{ log.Result.Version }}</td>
                  <td>
                    <span class="verdict" :data-state="log.Result.State">{{ states[log.Result.State] }}</span>
                  </td>
                  <td>{{ date(log.At) }}</td>
                  <td>
                    <button class="link" @click="picked = log">{{ t('admin.fingerprints.details') }}</button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>
        <template v-if="picked && selectedResult && ((section === 'check' && selectedResult.Account === account) || section === 'history')">
          <section :key="picked.ID" class="card space-y-3 p-5">
            <div class="bar">
              <h2>
                {{ name(selectedResult.Account) }}
                <span class="verdict" :data-state="selectedResult.State">{{
                  states[selectedResult.State]
                }}</span>
              </h2>
              <small>{{ date(picked.At) }} · v{{ selectedResult.Version }}</small>
            </div>
            <p>
              {{
                selectedResult.State === 'collected'
                  ? t('admin.fingerprints.reviewSource')
                  : selectedResult.Message
              }}
            </p>
            <div v-if="selectedResult.PlanID" class="rounded-lg bg-gray-50 p-3 dark:bg-dark-700">
              {{ t('admin.fingerprints.scheduledPlan') }}{{ selectedResult.PlanID }}
              {{ selectedResult.Decision || t('admin.fingerprints.noAction') }}
            </div>
            <div class="grid gap-2 md:grid-cols-3">
              <div>
                {{ t('admin.fingerprints.requested') }}{{ selectedResult.Model }} /
                {{ selectedResult.Effort }}
              </div>
              <div>{{ t('admin.fingerprints.mapped') }}{{ selectedResult.Sent }}</div>
              <div>
                {{ t('admin.fingerprints.response')
                }}{{ selectedResult.Reported || t('admin.fingerprints.missing') }} /
                {{ selectedResult.EffortReported || t('admin.fingerprints.missing') }}
              </div>
            </div>
            <p>
              {{
                t('admin.fingerprints.usage', {
                  usable: selectedResult.Usable,
                  excluded: selectedResult.Excluded,
                  output: selectedResult.Output,
                  reasoning: selectedResult.Reasoning
                })
              }}
            </p>
            <div
              v-if="selectedResult.Sample.Numbers?.length || selectedResult.Sample.Extra"
              class="rounded-lg bg-gray-50 p-3 dark:bg-dark-700"
            >
              <strong>{{ sampleSummary(selectedResult.Sample) }}</strong>
              <span v-if="selectedResult.Shape?.Unusual" class="ml-2 text-amber-700 dark:text-amber-300">
                {{ t('admin.fingerprints.unusual') }}
              </span>
              <p v-if="selectedResult.Shape">
                {{ t('admin.fingerprints.shapeRange', {
                  count: span(selectedResult.Shape.MinCount, selectedResult.Shape.MaxCount),
                  outside: span(selectedResult.Shape.MinOutside, selectedResult.Shape.MaxOutside),
                  extra: selectedResult.Shape.WithExtra,
                  total: selectedResult.Usable,
                  numeric: selectedResult.NumericUsable
                }) }}
              </p>
            </div>
            <div v-if="selectedResult.Distance && selectedResult.Envelope" class="overflow-x-auto">
              <table class="w-full text-left">
                <thead>
                  <tr>
                    <th>{{ t('admin.fingerprints.metric') }}</th>
                    <th>{{ t('admin.fingerprints.mean') }}</th>
                    <th>{{ t('admin.fingerprints.boundary') }}</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="[k, label] in metrics" :key="k" class="line">
                    <td>{{ label }}</td>
                    <td>{{ selectedResult.Distance[k].toFixed(4) }}</td>
                    <td>{{ selectedResult.Envelope[k].toFixed(4) }}</td>
                  </tr>
                </tbody>
              </table>
              <p>{{ t('admin.fingerprints.direction') }}</p>
            </div>
            <details v-if="selectedResult.Sample.Numbers?.length">
              <summary>
                {{ t('admin.fingerprints.raw') }} ·
                {{ t('admin.fingerprints.distinct', { n: new Set(selectedResult.Sample.Numbers).size }) }}
              </summary>
              <p>{{ selectedResult.Sample.Numbers.join(' ') }}</p>
            </details>
            <button
              v-if="selectedResult.State === 'collected'"
              class="btn btn-primary"
              @click="approve(selectedResult)"
            >
              {{ t('admin.fingerprints.approve') }}
            </button>
          </section>
        </template>
      </fieldset>
    </main>
  </AppLayout>
</template>
<style scoped>
.fp .verdict {
  display: inline-block;
  border-radius: 0.375rem;
  padding: 0.2rem 0.55rem;
  font-weight: 600;
  font-size: 0.8rem;
  background: #64748b1a;
}
.fp .verdict:is([data-state='shift'], [data-state='conflict'], [data-state='error']) {
  color: #be123c;
  background: #ffe4e6;
}
.fp .verdict:is([data-state='review'], [data-state='limited'], [data-state='mapping']) {
  color: #92400e;
  background: #fef3c7;
}
.fp .verdict[data-state='consistent'] {
  color: #115e59;
  background: #ccfbf1;
}
.fp .verdict[data-state='collected'] {
  color: #1e40af;
  background: #dbeafe;
}

.fp {
  --ink: #087c70;
  --edge: #dce6eb;
  --soft: #f6f9fb;
  --pale: #effbf7;
  --muted: #607188;
  --panel: #fff;
  --warn: #93520a;
  font-variant-numeric: tabular-nums;
}
:global(.dark .fp) {
  --ink: #5eead4;
  --edge: #324355;
  --soft: #192638;
  --pale: #103537;
  --muted: #a0b3c8;
  --panel: #122031;
  --warn: #facc76;
}
.fp .card {
  background: var(--panel);
  border: 1px solid var(--edge);
  box-shadow: 0 2px 5px #12314505;
  border-radius: 16px;
  min-width: 0;
}
.fp .bar,
.fp .actions,
.fp .heading,
.fp nav,
.fp h2,
.fp .link,
.fp .btn,
.fp .notice,
.fp nav button,
.fp .warning {
  display: flex;
  align-items: center;
  gap: 8px;
}
.fp .bar {
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 12px;
}
.fp .heading {
  gap: 12px;
  min-width: 0;
}
.fp .actions {
  flex-wrap: wrap;
  gap: 10px;
}
.fp h2 {
  font-size: 16px;
  font-weight: 650;
}
.fp h2 svg,
.fp .link,
.fp summary,
.fp .count b {
  color: var(--ink);
}
.fp small,
.fp p,
.fp .count {
  font-size: 13px;
  line-height: 1.6;
  color: var(--muted);
}
.fp .link,
.fp summary {
  cursor: pointer;
  font-weight: 550;
  font-size: 13px;
}
.fp .link:hover,
.fp summary:hover {
  text-decoration: underline;
  text-underline-offset: 3px;
}
.fp .btn {
  font-size: 13px;
  min-height: 37px;
  padding: 8px 14px;
  border-radius: 10px;
  justify-content: center;
}
.fp .btn-primary {
  background: #087f72;
  color: white;
}
.fp .btn-primary:hover {
  background: #05675d;
}
.fp .btn-secondary {
  border: 1px solid var(--edge);
  background: var(--panel);
}
.fp .btn-secondary:hover {
  background: var(--soft);
}
.fp .mark,
.fp .rev {
  display: grid;
  place-items: center;
  background: var(--pale);
  color: var(--ink);
  border-radius: 12px;
  width: 46px;
  height: 46px;
  flex-shrink: 0;
}
.fp .mark {
  background: #087f72;
  color: white;
}
.fp .rev {
  background: var(--soft);
  width: 38px;
  height: 38px;
  border-radius: 9px;
}
.fp nav {
  padding: 4px;
  background: var(--panel);
  border-radius: 13px;
  border: 1px solid var(--edge);
  gap: 3px;
}
.fp nav button {
  justify-content: center;
  font-weight: 550;
  min-height: 37px;
  padding: 7px 15px;
  border-radius: 9px;
  color: var(--muted);
}
.fp nav button:hover {
  background: var(--soft);
}
.fp nav button[aria-pressed='true'] {
  background: var(--pale);
  color: var(--ink);
  box-shadow: inset 0 0 0 1px #0d948833;
}
.fp .profile-fields,
.fp .layout,
.fp .pair {
  display: grid;
  gap: 16px;
  grid-template-columns: minmax(0, 1.15fr) minmax(0, 1fr) minmax(0, 0.65fr);
}
.fp .layout {
  grid-template-columns: minmax(0, 1.12fr) minmax(0, 1fr);
}
.fp .pair {
  grid-template-columns: minmax(0, 1.6fr) minmax(0, 1fr);
}
.fp label {
  min-width: 0;
  font-size: 13px;
  font-weight: 500;
}
.fp .input {
  width: 100%;
  border-radius: 10px;
  font-weight: 400;
  font-size: 14px;
  line-height: 1.5;
  border-color: var(--edge);
  min-height: 41px;
}
.fp label .input {
  margin-top: 6px;
}
.fp .input:focus {
  border-color: #0d9488;
  box-shadow: 0 0 0 3px #0d94881a;
}
.fp .line {
  border-top: 1px solid var(--edge);
  padding-top: 15px;
}
.fp .notice,
.fp .probe,
.fp .policy {
  padding: 12px 14px;
  background: var(--soft);
  border-radius: 10px;
}
.fp .probe > .bar {
  align-items: baseline;
}
.fp .notice {
  background: var(--pale);
  color: var(--ink);
}
.fp .danger {
  background: #ffe4e6;
  color: #9f1239;
}
.fp .policy {
  padding: 16px;
}
.fp .policy .heading {
  font-size: 14px;
  font-weight: 600;
  gap: 8px;
}
.fp .toggle {
  appearance: none;
  position: relative;
  background: #94a3b8;
  border: none;
  width: 38px;
  height: 22px;
  border-radius: 20px;
  cursor: pointer;
  transition: background 0.15s;
}
.fp .toggle:checked {
  background: #0d9488;
}
.fp .toggle::after {
  content: '';
  position: absolute;
  top: 3px;
  left: 3px;
  height: 16px;
  width: 16px;
  border-radius: 50%;
  background: white;
  box-shadow: 0 1px 3px #0002;
  transition: transform 0.15s;
}
.fp .toggle:checked::after {
  transform: translateX(16px);
}
.fp .limits {
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  gap: 6px;
}
.fp .limits button {
  padding: 8px 1px;
  font-size: 13px;
  border-radius: 8px;
  border: 1px solid var(--edge);
  background: var(--panel);
}
.fp .limits button[aria-pressed='true'] {
  background: #087f72;
  border-color: #087f72;
  color: white;
}
.fp .warning {
  color: var(--warn);
  align-items: flex-start;
}
.fp .warning svg {
  flex-shrink: 0;
  margin-top: 2px;
}
.fp .sequence textarea {
  display: block;
  resize: vertical;
  min-height: 116px;
}
.fp .track {
  margin-top: 9px;
  height: 4px;
  border-radius: 4px;
  background: var(--edge);
  overflow: hidden;
}
.fp .track span {
  display: block;
  height: 100%;
  background: #0d9488;
}
.fp .revision {
  border: 1px solid var(--edge);
  padding: 12px;
  border-radius: 12px;
  margin-bottom: 8px;
}
.fp .current {
  background: var(--pale);
  border-color: #14b8a642;
}
.fp .current .rev {
  background: var(--panel);
}
.fp .now {
  color: var(--ink);
  font-size: 12px;
  margin-left: 5px;
}
.fp .empty {
  color: var(--muted);
  display: grid;
  justify-items: center;
  align-content: center;
  gap: 12px;
  min-height: 186px;
  font-size: 13px;
}
.fp .empty svg {
  width: 48px;
  height: 48px;
  stroke-width: 1.15;
  opacity: 0.55;
}
.fp td,
.fp th {
  padding: 12px;
}
.fp th {
  font-size: 13px;
  background: var(--soft);
  color: var(--muted);
}
.fp tr:hover td {
  background: var(--pale);
}
.fp fieldset:disabled button,
.fp button:disabled {
  opacity: 0.48;
  cursor: not-allowed;
}
@media (max-width: 1100px) {
  .fp .layout {
    grid-template-columns: minmax(0, 1fr);
  }
}
@media (max-width: 760px) {
  .fp .card {
    padding: 16px;
  }
  .fp .topbar {
    flex-wrap: nowrap;
    gap: 6px;
  }
  .fp .refresh {
    width: 33px;
    min-height: 33px;
    padding: 4px;
  }
  .fp nav {
    flex: 1;
    gap: 0;
    padding: 3px;
  }
  .fp nav button {
    font-size: 12px;
    padding: 6px 3px;
    flex: auto;
    min-height: 32px;
    white-space: nowrap;
  }
  .fp nav button svg,
  .fp .refresh span {
    display: none;
  }
  .fp .profile-fields {
    grid-template-columns: minmax(0, 1.5fr) minmax(0, 1fr);
    gap: 10px;
  }
  .fp .profile-fields label:first-child {
    grid-column: 1/-1;
  }
  .fp .actions {
    gap: 8px;
  }
  .fp .actions .btn {
    padding: 7px 9px;
    font-size: 12px;
    gap: 5px;
  }
  .fp .policy {
    padding: 12px;
  }
  .fp .empty {
    min-height: 106px;
  }
  .fp .pair {
    gap: 10px;
  }
}
</style>
