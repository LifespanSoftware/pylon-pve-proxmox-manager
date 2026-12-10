import { useEffect, useRef, useState } from 'react'
import { AlertTriangle, Bell as BellIcon, CheckCheck, Info, XCircle } from 'lucide-react'
import { Alert, api } from './api'
import { ago, Spinner, usePoll } from './ui'

const ICON = { err: XCircle, warn: AlertTriangle, info: Info }

/** The bell in the top bar: new problems Pylon noticed, newest first. */
export default function Bell({ go }: { go: (to: string) => void }) {
  const [open, setOpen] = useState(false)
  const count = usePoll(() => api<{ unread: number }>('/api/alerts?count=1'), 60 * 1000)
  const [list, setList] = useState<Alert[] | null>(null)
  const ref = useRef<HTMLDivElement>(null)
  const unread = count.data?.unread || 0

  const load = () => api<{ alerts: Alert[] }>('/api/alerts').then((r) => setList(r.alerts)).catch(() => setList([]))
  useEffect(() => {
    if (!open) return
    load()
    const close = (e: MouseEvent) => { if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false) }
    const esc = (e: KeyboardEvent) => { if (e.key === 'Escape') setOpen(false) }
    document.addEventListener('mousedown', close)
    document.addEventListener('keydown', esc)
    return () => { document.removeEventListener('mousedown', close); document.removeEventListener('keydown', esc) }
  }, [open])

  const read = async (body: { ids?: string[]; all?: boolean }) => {
    try { await api('/api/alerts/read', { body }); count.reload(); load() } catch { /* shown next poll */ }
  }
  const openAlert = (a: Alert) => {
    if (!a.read) read({ ids: [a.id] })
    setOpen(false)
    if (a.link) go(a.link)
  }

  return (
    <div className="bell" ref={ref}>
      <button className="btn ghost icon" aria-label={unread ? `${unread} new alerts` : 'Alerts'} title="Alerts" aria-expanded={open} onClick={() => setOpen(!open)}>
        <BellIcon size={17} />
        {unread > 0 && <span className="bell-dot">{unread > 99 ? '99+' : unread}</span>}
      </button>
      {open && (
        <div className="bell-panel" role="dialog" aria-label="Alerts">
          <div className="bell-head">
            <b>Alerts</b>
            <div className="spacer" />
            {unread > 0 && <button className="btn sm ghost" onClick={() => read({ all: true })}><CheckCheck size={13} />Mark all read</button>}
          </div>
          <div className="bell-list">
            {list === null ? <div style={{ padding: 16 }}><Spinner /></div>
              : list.length === 0 ? <div className="small muted" style={{ padding: 16 }}>Nothing yet. New errors, failed backups, full storage and offline nodes show up here.</div>
              : list.slice(0, 50).map((a) => {
                const Icon = ICON[a.level] || Info
                return (
                  <button key={a.id} className={`bell-item ${a.read ? '' : 'unread'}`} onClick={() => openAlert(a)}>
                    <Icon size={15} color={`var(--${a.level === 'info' ? 'info' : a.level})`} style={{ flex: 'none', marginTop: 2 }} />
                    <span style={{ minWidth: 0, flex: 1 }}>
                      <span className="bell-title">{a.title}{a.count ? <span className="muted"> ×{a.count + 1}</span> : null}</span>
                      {a.detail && <span className="bell-detail">{a.detail}</span>}
                      <span className="bell-meta">{ago(a.time)}{a.sent?.length ? ` · sent by ${a.sent.join(' and ')}` : ''}{a.failed ? ` · couldn't send: ${a.failed}` : ''}</span>
                    </span>
                  </button>
                )
              })}
          </div>
          <div className="bell-foot small"><a href="#/settings/alerts" onClick={() => setOpen(false)}>Email and push alerts</a></div>
        </div>
      )}
    </div>
  )
}
