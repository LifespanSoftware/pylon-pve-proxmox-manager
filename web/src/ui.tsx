import { createContext, ReactNode, useCallback, useContext, useEffect, useRef, useState } from 'react'
import { AlertTriangle, Box, CheckCircle2, Info, Monitor, X, XCircle, Disc3, Package, ServerCog } from 'lucide-react'

// ---------- formatting ----------
export function bytes(n?: number, digits = 1): string {
  if (n === undefined || n === null || isNaN(n)) return '–'
  const u = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
  let i = 0
  while (Math.abs(n) >= 1024 && i < u.length - 1) {
    n /= 1024
    i++
  }
  return `${n.toFixed(i === 0 ? 0 : digits)} ${u[i]}`
}
export const pct = (a?: number, b?: number) => (a && b ? Math.min(100, (a / b) * 100) : 0)
export function duration(sec?: number): string {
  if (!sec || sec < 0) return '–'
  const d = Math.floor(sec / 86400), h = Math.floor((sec % 86400) / 3600), m = Math.floor((sec % 3600) / 60), s = Math.floor(sec % 60)
  if (d) return `${d}d ${h}h`
  if (h) return `${h}h ${m}m`
  if (m) return `${m}m ${s}s`
  return `${s}s`
}
export function ago(t?: string | number): string {
  if (!t) return '–'
  const ms = typeof t === 'number' ? t * 1000 : Date.parse(t)
  const s = (Date.now() - ms) / 1000
  if (s < -60) return 'in ' + duration(-s)
  if (s < 45) return 'just now'
  return duration(s).split(' ')[0] + ' ago'
}
export function until(t?: string): string {
  if (!t) return '–'
  const s = (Date.parse(t) - Date.now()) / 1000
  return s <= 0 ? 'now' : 'in ' + duration(s).split(' ').slice(0, 2).join(' ')
}
export const dateTime = (t?: string | number) =>
  t ? new Date(typeof t === 'number' ? t * 1000 : t).toLocaleString(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : '–'

// ---------- hooks ----------
export function usePoll<T>(fn: () => Promise<T>, ms: number, deps: any[] = []) {
  const [data, setData] = useState<T | undefined>()
  const [error, setError] = useState<string | undefined>()
  const [loading, setLoading] = useState(true)
  const fnRef = useRef(fn)
  fnRef.current = fn
  const reload = useCallback(async () => {
    try {
      const d = await fnRef.current()
      setData(d)
      setError(undefined)
    } catch (e: any) {
      setError(e.message || String(e))
    } finally {
      setLoading(false)
    }
  }, [])
  useEffect(() => {
    setLoading(true)
    reload()
    if (!ms) return
    const t = setInterval(() => document.visibilityState === 'visible' && reload(), ms)
    return () => clearInterval(t)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps)
  return { data, error, loading, reload, setData }
}

// ---------- toasts ----------
type Toast = { id: number; kind: 'ok' | 'err' | 'info'; text: string }
const ToastCtx = createContext<(kind: Toast['kind'], text: string) => void>(() => {})
export const useToast = () => useContext(ToastCtx)
export function ToastProvider({ children }: { children: ReactNode }) {
  const [list, setList] = useState<Toast[]>([])
  const push = useCallback((kind: Toast['kind'], text: string) => {
    const id = Math.random()
    setList((l) => [...l, { id, kind, text }])
    setTimeout(() => setList((l) => l.filter((t) => t.id !== id)), kind === 'err' ? 8000 : 4000)
  }, [])
  return (
    <ToastCtx.Provider value={push}>
      {children}
      <div className="toasts" role="status">
        {list.map((t) => (
          <div key={t.id} className={`toast ${t.kind}`}>
            {t.kind === 'ok' ? <CheckCircle2 size={17} color="var(--ok)" /> : t.kind === 'err' ? <XCircle size={17} color="var(--err)" /> : <Info size={17} color="var(--accent)" />}
            <div style={{ flex: 1 }}>{t.text}</div>
          </div>
        ))}
      </div>
    </ToastCtx.Provider>
  )
}

// ---------- components ----------
export function Card({ title, icon, actions, children, flush, className = '' }: { title?: ReactNode; icon?: ReactNode; actions?: ReactNode; children: ReactNode; flush?: boolean; className?: string }) {
  return (
    <section className={`card ${className}`}>
      {title && (
        <div className="card-head">
          {icon}
          <h2>{title}</h2>
          <div className="spacer" />
          {actions}
        </div>
      )}
      <div className={`card-body ${flush ? 'flush' : ''}`}>{children}</div>
    </section>
  )
}

export function Stat({ label, value, sub, icon, tone }: { label: string; value: ReactNode; sub?: ReactNode; icon?: ReactNode; tone?: string }) {
  return (
    <div className="card stat">
      <div className="row">
        <div className="stat-label">{label}</div>
        <div className="spacer" />
        {icon && <div className="icon-tile" style={tone ? { background: `var(--${tone}-soft)`, color: `var(--${tone})` } : undefined}>{icon}</div>}
      </div>
      <div className="stat-value">{value}</div>
      {sub && <div className="stat-sub">{sub}</div>}
    </div>
  )
}

export function Meter({ value, label, detail }: { value: number; label?: string; detail?: string }) {
  const tone = value > 90 ? 'err' : value > 75 ? 'warn' : ''
  return (
    <div className="meter-row">
      {label !== undefined && <span className="muted">{label}</span>}
      {detail !== undefined && <span className="right">{detail}</span>}
      <div className={`meter ${tone}`}>
        <div style={{ width: `${Math.max(0, Math.min(100, value))}%` }} />
      </div>
    </div>
  )
}

const statusTone: Record<string, string> = {
  running: 'ok', online: 'ok', ok: 'ok', OK: 'ok', available: 'ok', stopped: '', paused: 'warn', warning: 'warn',
  error: 'err', offline: 'err', unknown: 'warn', queued: '', skipped: 'warn',
}
export function StatusBadge({ status, label }: { status: string; label?: string }) {
  const tone = statusTone[status] ?? (status?.startsWith('WARN') ? 'warn' : 'err')
  return (
    <span className={`badge ${tone}`}>
      <span className={`dot ${tone} ${status === 'running' && label === undefined ? '' : ''}`} />
      {label ?? status}
    </span>
  )
}

export function RunBadge({ status }: { status: string }) {
  const map: Record<string, [string, string]> = { running: ['info', 'Running'], ok: ['ok', 'Succeeded'], warning: ['warn', 'Partial'], error: ['err', 'Failed'] }
  const [tone, text] = map[status] || ['', status]
  return (
    <span className={`badge ${tone}`}>
      <span className={`dot ${tone === 'info' ? 'pulse' : tone}`} style={tone === 'info' ? { background: 'var(--info)' } : undefined} />
      {text}
    </span>
  )
}

export function GuestIcon({ type }: { type: string }) {
  const icon = type === 'lxc' ? <Box size={16} /> : type === 'iso' ? <Disc3 size={16} /> : type === 'vztmpl' ? <Package size={16} /> : type === 'host' ? <ServerCog size={16} /> : <Monitor size={16} />
  return <div className={`guest-icon ${type}`}>{icon}</div>
}

export function Tags({ tags }: { tags?: string }) {
  if (!tags) return null
  return (
    <>
      {tags.split(/[;, ]/).filter(Boolean).map((t) => (
        <span className="tag" key={t}>{t}</span>
      ))}
    </>
  )
}

export function Spinner() {
  return <div className="spinner" aria-label="Loading" />
}

export function Empty({ icon, title, children, action }: { icon: ReactNode; title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty">
      <div className="icon-tile">{icon}</div>
      <h3>{title}</h3>
      {children && <div style={{ maxWidth: 420 }}>{children}</div>}
      {action}
    </div>
  )
}

export function Callout({ tone = 'info', children }: { tone?: 'info' | 'warn' | 'err'; children: ReactNode }) {
  return (
    <div className={`callout ${tone}`}>
      {tone === 'info' ? <Info size={17} color="var(--info)" /> : <AlertTriangle size={17} color={`var(--${tone})`} />}
      <div>{children}</div>
    </div>
  )
}

export function Modal({ title, onClose, children, footer, wide }: { title: ReactNode; onClose: () => void; children: ReactNode; footer?: ReactNode; wide?: boolean }) {
  useEffect(() => {
    const k = (e: KeyboardEvent) => e.key === 'Escape' && onClose()
    window.addEventListener('keydown', k)
    return () => window.removeEventListener('keydown', k)
  }, [onClose])
  return (
    <>
      <div className="overlay modal-overlay" onClick={onClose} />
      <div className={`modal ${wide ? 'wide' : ''}`} role="dialog" aria-modal="true">
        <div className="modal-head">
          <h2>{title}</h2>
          <div className="spacer" />
          <button className="btn ghost icon sm" onClick={onClose} aria-label="Close"><X size={16} /></button>
        </div>
        <div className="modal-body">{children}</div>
        {footer && <div className="modal-foot">{footer}</div>}
      </div>
    </>
  )
}

export function Drawer({ onClose, head, children }: { onClose: () => void; head: ReactNode; children: ReactNode }) {
  useEffect(() => {
    const k = (e: KeyboardEvent) => e.key === 'Escape' && onClose()
    window.addEventListener('keydown', k)
    return () => window.removeEventListener('keydown', k)
  }, [onClose])
  return (
    <>
      <div className="overlay" onClick={onClose} />
      <aside className="drawer" role="dialog" aria-modal="true">
        <div className="drawer-head">
          {head}
          <div className="spacer" />
          <button className="btn ghost icon" onClick={onClose} aria-label="Close"><X size={18} /></button>
        </div>
        <div className="drawer-body">{children}</div>
      </aside>
    </>
  )
}

export function Field({ label, hint, children, full }: { label: string; hint?: ReactNode; children: ReactNode; full?: boolean }) {
  return (
    <div className={`field ${full ? 'full' : ''}`}>
      <label>{label}</label>
      {children}
      {hint && <div className="hint">{hint}</div>}
    </div>
  )
}

export function Segmented<T extends string>({ value, options, onChange }: { value: T; options: { value: T; label: string }[]; onChange: (v: T) => void }) {
  return (
    <div className="segmented">
      {options.map((o) => (
        <button key={o.value} type="button" className={o.value === value ? 'on' : ''} onClick={() => onChange(o.value)}>{o.label}</button>
      ))}
    </div>
  )
}

export function Confirm({ title, body, confirm, danger, onConfirm, onClose }: { title: string; body: ReactNode; confirm: string; danger?: boolean; onConfirm: () => Promise<void> | void; onClose: () => void }) {
  const [busy, setBusy] = useState(false)
  return (
    <Modal title={title} onClose={onClose} footer={
      <>
        <button className="btn" onClick={onClose}>Cancel</button>
        <button className={`btn ${danger ? 'danger solid' : 'primary'}`} disabled={busy} onClick={async () => {
          setBusy(true)
          try { await onConfirm(); onClose() } finally { setBusy(false) }
        }}>{busy && <Spinner />}{confirm}</button>
      </>
    }>
      <div>{body}</div>
    </Modal>
  )
}

/** Smooth area chart for 1–2 series, values normalised by `max`. */
export function AreaChart({ series, max, height = 120, format }: { series: { values: number[]; color: string; label: string }[]; max?: number; height?: number; format?: (v: number) => string }) {
  const W = 600, H = height
  const n = Math.max(...series.map((s) => s.values.length), 2)
  const top = max ?? Math.max(1e-9, ...series.flatMap((s) => s.values)) * 1.15
  const pts = (vals: number[]) => vals.map((v, i) => [(i / (n - 1)) * W, H - (Math.min(v, top) / top) * (H - 6) - 2] as const)
  const path = (p: readonly (readonly [number, number])[]) =>
    p.reduce((acc, [x, y], i, a) => {
      if (i === 0) return `M${x},${y}`
      const [px, py] = a[i - 1]
      const cx = (px + x) / 2
      return acc + ` C${cx},${py} ${cx},${y} ${x},${y}`
    }, '')
  const last = series.map((s) => s.values[s.values.length - 1])
  return (
    <div>
      <svg className="chart" viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" style={{ height }}>
        <defs>
          {series.map((s, i) => (
            <linearGradient key={i} id={`g${i}${s.label.replace(/\W/g, '')}`} x1="0" x2="0" y1="0" y2="1">
              <stop offset="0%" stopColor={s.color} stopOpacity="0.28" />
              <stop offset="100%" stopColor={s.color} stopOpacity="0" />
            </linearGradient>
          ))}
        </defs>
        {[0.25, 0.5, 0.75].map((f) => (
          <line key={f} x1="0" x2={W} y1={H * f} y2={H * f} stroke="var(--border)" strokeDasharray="3 4" vectorEffect="non-scaling-stroke" />
        ))}
        {series.map((s, i) => {
          const p = pts(s.values)
          if (p.length < 2) return null
          const d = path(p)
          return (
            <g key={i}>
              <path d={`${d} L${W},${H} L0,${H} Z`} fill={`url(#g${i}${s.label.replace(/\W/g, '')})`} />
              <path d={d} fill="none" stroke={s.color} strokeWidth="2" vectorEffect="non-scaling-stroke" />
            </g>
          )
        })}
      </svg>
      <div className="chart-legend">
        {series.map((s, i) => (
          <span key={i}><i style={{ background: s.color }} />{s.label}{format && last[i] !== undefined ? ` · ${format(last[i])}` : ''}</span>
        ))}
      </div>
    </div>
  )
}

/** Circular gauge used on node cards. */
export function Ring({ value, label, sub }: { value: number; label: string; sub?: string }) {
  const r = 26, c = 2 * Math.PI * r
  const tone = value > 90 ? 'var(--err)' : value > 75 ? 'var(--warn)' : 'var(--accent)'
  return (
    <div className="row" style={{ gap: 12 }}>
      <svg width="64" height="64" className="progress-ring">
        <circle cx="32" cy="32" r={r} stroke="var(--bg-sunken)" strokeWidth="7" fill="none" />
        <circle cx="32" cy="32" r={r} stroke={tone} strokeWidth="7" fill="none" strokeLinecap="round" strokeDasharray={c} strokeDashoffset={c * (1 - value / 100)} style={{ transition: 'stroke-dashoffset .6s' }} />
        <text x="32" y="32" transform="rotate(90 32 32)" textAnchor="middle" dominantBaseline="central" fontSize="13" fontWeight="650" fill="var(--text)">{Math.round(value)}%</text>
      </svg>
      <div>
        <div style={{ fontWeight: 600 }}>{label}</div>
        {sub && <div className="small muted">{sub}</div>}
      </div>
    </div>
  )
}
