// Backup schedules: a friendly builder on top of 5-field cron (minute hour
// day-of-month month weekday), which is what the server runs. Every builder
// state turns into cron, and any cron Pylon wrote parses back into the builder.

export type Freq = 'manual' | 'hourly' | 'hours' | 'daily' | 'weekly' | 'monthly' | 'custom'

export interface Schedule {
  freq: Freq
  hour: number // 0-23 (start hour for "every N hours")
  minute: number // 0-59
  everyHours: number // 2,3,4,6,8,12
  days: number[] // 0=Sun … 6=Sat
  dayOfMonth: number // 1-28
  custom: string
}

export const EVERY_HOURS = [2, 3, 4, 6, 8, 12]
export const DAY_NAMES = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']
// Weekday chips start on Monday.
export const WEEK_ORDER = [1, 2, 3, 4, 5, 6, 0]

export const defaultSchedule = (): Schedule => ({
  freq: 'daily', hour: 2, minute: 30, everyHours: 6, days: [1, 2, 3, 4, 5], dayOfMonth: 1, custom: '30 2 * * *',
})

const num = (s: string, min: number, max: number) => {
  if (!/^\d+$/.test(s)) return null
  const n = parseInt(s, 10)
  return n >= min && n <= max ? n : null
}

/** Parse cron into the builder. Anything it can't express comes back as custom. */
export function parseSchedule(spec: string): Schedule {
  const base = defaultSchedule()
  const s = (spec || '').trim().replace(/\s+/g, ' ')
  if (!s) return { ...base, freq: 'manual', custom: '' }
  const custom = { ...base, freq: 'custom' as Freq, custom: s }
  const f = s.split(' ')
  if (f.length !== 5) return custom
  const [mi, hr, dom, mon, dow] = f
  const minute = num(mi, 0, 59)
  if (minute === null || mon !== '*') return custom

  if (hr === '*' && dom === '*' && dow === '*') return { ...base, freq: 'hourly', minute, custom: s }

  const step = hr.match(/^(\*|\d+)\/(\d+)$/)
  if (step && dom === '*' && dow === '*') {
    const start = step[1] === '*' ? 0 : num(step[1], 0, 23)
    const n = num(step[2], 1, 23)
    if (start !== null && n !== null && EVERY_HOURS.includes(n) && start < n) {
      return { ...base, freq: 'hours', hour: start, minute, everyHours: n, custom: s }
    }
    return custom
  }

  const hour = num(hr, 0, 23)
  if (hour === null) return custom
  if (dom === '*' && dow === '*') return { ...base, freq: 'daily', hour, minute, custom: s }
  if (dom === '*' && /^[0-7](,[0-7])*$/.test(dow)) {
    const days = [...new Set(dow.split(',').map((d) => parseInt(d, 10) % 7))].sort()
    if (days.length === 7) return { ...base, freq: 'daily', hour, minute, custom: s }
    return { ...base, freq: 'weekly', hour, minute, days, custom: s }
  }
  const d = num(dom, 1, 28)
  if (d !== null && dow === '*') return { ...base, freq: 'monthly', hour, minute, dayOfMonth: d, custom: s }
  return custom
}

/** Build cron from the builder. */
export function buildSchedule(s: Schedule): string {
  const m = s.minute, h = s.hour
  switch (s.freq) {
    case 'manual': return ''
    case 'hourly': return `${m} * * * *`
    case 'hours': return `${m} ${h % s.everyHours}/${s.everyHours} * * *`
    case 'daily': return `${m} ${h} * * *`
    case 'weekly': {
      const days = [...new Set(s.days)].sort()
      if (days.length === 0 || days.length === 7) return `${m} ${h} * * *`
      return `${m} ${h} * * ${days.join(',')}`
    }
    case 'monthly': return `${m} ${h} ${s.dayOfMonth} * *`
    case 'custom': return s.custom.trim().replace(/\s+/g, ' ')
  }
}

const pad = (n: number) => String(n).padStart(2, '0')
export const hhmm = (h: number, m: number) => `${pad(h)}:${pad(m)}`
const ordinal = (n: number) => n + (n % 10 === 1 && n !== 11 ? 'st' : n % 10 === 2 && n !== 12 ? 'nd' : n % 10 === 3 && n !== 13 ? 'rd' : 'th')

/** Plain-English description, e.g. "Daily at 02:30" or "Mon, Wed, Fri at 01:00". */
export function describeSchedule(spec: string): string {
  const s = parseSchedule(spec)
  const at = hhmm(s.hour, s.minute)
  switch (s.freq) {
    case 'manual': return 'Manual only'
    case 'hourly': return `Hourly at :${pad(s.minute)}`
    case 'hours': return `Every ${s.everyHours} hours from ${at}`
    case 'daily': return `Daily at ${at}`
    case 'weekly': {
      const d = s.days.join(',')
      if (d === '1,2,3,4,5') return `Weekdays at ${at}`
      if (d === '0,6') return `Weekends at ${at}`
      return `${WEEK_ORDER.filter((x) => s.days.includes(x)).map((x) => DAY_NAMES[x]).join(', ')} at ${at}`
    }
    case 'monthly': return `Monthly on the ${ordinal(s.dayOfMonth)} at ${at}`
    case 'custom': return `cron ${s.custom}`
  }
}
