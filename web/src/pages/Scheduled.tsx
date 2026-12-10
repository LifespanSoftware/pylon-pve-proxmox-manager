import { useState } from 'react'
import { CalendarClock, CircleArrowUp, CloudUpload, Eraser, Play, ServerCog, Wrench } from 'lucide-react'
import { api } from '../api'
import { ago, Callout, Card, dateTime, Empty, RunBadge, Spinner, until, usePoll, useToast } from '../ui'

interface Result { started: string; finished?: string; status: 'running' | 'ok' | 'warning' | 'error'; detail?: string; runId?: string }
interface ScheduledJob {
  id: string; name: string; kind: 'backup' | 'host' | 'cleanup' | 'update' | 'housekeeping'; schedule: string; when: string
  enabled: boolean; next?: string; last?: Result; link?: string; right: string; canRun: boolean; allowed: boolean; note?: string; count?: number
}

const KIND_ICON = { backup: CloudUpload, host: ServerCog, cleanup: Eraser, update: CircleArrowUp, housekeeping: Wrench }

export default function Scheduled({ go }: { go: (to: string) => void }) {
  const toast = useToast()
  const list = usePoll(() => api<ScheduledJob[]>('/api/scheduled'), 10000)
  const [busy, setBusy] = useState('')

  const runNow = async (j: ScheduledJob) => {
    setBusy(j.id)
    try {
      const r = await api<{ runId?: string; detail?: string }>(`/api/scheduled/${encodeURIComponent(j.id)}/run`, { method: 'POST' })
      toast('ok', `${j.name}: started${r.detail ? ' (' + r.detail + ')' : ''}`)
      setTimeout(list.reload, 800)
    } catch (e: any) { toast('err', `${j.name}: ${e.message}`) } finally { setBusy('') }
  }

  const jobs = list.data || []
  return (
    <div className="stack">
      <div className="page-head">
        <div><h1>Scheduled jobs</h1><p>Everything Pylon does by itself: when each last ran and how it went, when it runs next, and Run now.</p></div>
      </div>
      {list.error && <Callout tone="err">{list.error}</Callout>}
      <Card flush>
        {!list.data ? <div className="card-body"><Spinner /></div> : jobs.length === 0 ? <Empty icon={<CalendarClock size={20} />} title="No scheduled jobs" /> : (
          <div style={{ overflowX: 'auto' }}>
            <table className="table">
              <thead><tr><th>Job</th><th>Schedule</th><th>Last run</th><th>Result</th><th>Next run</th><th /></tr></thead>
              <tbody>
                {jobs.map((j) => {
                  const Icon = KIND_ICON[j.kind] || CalendarClock
                  return (
                    <tr key={j.id}>
                      <td style={{ maxWidth: 280 }}>
                        <div className="row" style={{ gap: 8, alignItems: 'flex-start' }}>
                          <Icon size={15} className="muted" style={{ marginTop: 2, flex: 'none' }} />
                          <div style={{ minWidth: 0 }}>
                            {j.link ? <a href={'#/' + j.link} onClick={(e) => { e.preventDefault(); go(j.link!) }}><b>{j.name}</b></a> : <b>{j.name}</b>}
                            {j.note && <div className="small" style={{ color: 'var(--warn)' }}>{j.note}</div>}
                          </div>
                        </div>
                      </td>
                      <td className="small">{j.enabled ? j.when : <span className="muted">Off{j.schedule ? ` (${j.when})` : ''}</span>}</td>
                      <td className="small" title={j.last ? dateTime(j.last.started) : undefined}>{j.last ? ago(j.last.started) : <span className="muted">Never</span>}</td>
                      <td className="small" style={{ maxWidth: 320 }}>
                        {j.last ? <div className="stack" style={{ gap: 2 }}>
                          <span><RunBadge status={j.last.status} /></span>
                          {j.last.detail && <span className="muted ellipsis" title={j.last.detail}>{j.last.detail}</span>}
                          {j.last.runId && <a className="small" href="#/backups/history">See the run</a>}
                        </div> : <span className="muted">—</span>}
                      </td>
                      <td className="small" title={j.next ? dateTime(j.next) : undefined}>{j.next ? until(j.next) : <span className="muted">—</span>}</td>
                      <td className="actions">
                        {j.allowed && <button className="btn sm" disabled={busy === j.id || j.last?.status === 'running'} onClick={() => runNow(j)}>{busy === j.id ? <Spinner /> : <Play size={13} />}Run now</button>}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      <div className="small muted">Scheduled backups and host config copies run with the API token from Settings. Run now uses your own sign-in, so Proxmox's permissions for you apply.</div>
    </div>
  )
}
