import { useEffect, useState } from 'react'
import { Download, ScrollText, Search } from 'lucide-react'
import { api, AuditEntry } from '../api'
import { Card, dateTime, ago, Empty, Segmented, Spinner, usePoll } from '../ui'

const AREAS = [
  { value: '', label: 'All' },
  { value: 'login', label: 'Sign-ins' },
  { value: 'job', label: 'Jobs' },
  { value: 'target', label: 'Targets' },
  { value: 'restore', label: 'Restores' },
  { value: 'backup', label: 'Backups' },
  { value: 'settings', label: 'Settings' },
  { value: 'history', label: 'History' },
  { value: 'user', label: 'Users' },
  { value: 'tfa', label: 'Two-step' },
  { value: 'error', label: 'Errors' },
  { value: 'agent', label: 'Agents' },
]

const LABELS: Record<string, string> = {
  login: 'Signed in', logout: 'Signed out',
  'settings.update': 'Changed settings', 'settings.token': 'Set API token',
  'target.create': 'Added target', 'target.update': 'Edited target', 'target.delete': 'Removed target',
  'job.create': 'Created job', 'job.update': 'Edited job', 'job.delete': 'Deleted job', 'job.run': 'Ran job',
  'backup.now': 'Backed up now', 'backup.verify': 'Checked backups', 'update.run': 'Started update', 'update.auto': 'Changed automatic updates', 'update.backup.download': 'Downloaded pre-update backup', 'backup.delete': 'Deleted backup', 'backup.download': 'Downloaded backup', 'backup.upload': 'Uploaded backup', 'restore': 'Started restore',
  'run.cancel': 'Cancelled run', 'history.delete': 'Deleted history entry', 'history.delete-failed': 'Deleted failed runs', 'cleanup.run': 'Cleaned up host', 'cleanup.settings': 'Changed host cleanup',
  'library.upload': 'Uploaded to library', 'library.download': 'Sent library file to node', 'library.delete': 'Deleted library file', 'library.dedupe': 'Removed local duplicates',
  'hostconfig.settings': 'Changed host config backup', 'hostconfig.run': 'Backed up host config', 'hostconfig.download': 'Downloaded host config', 'hostconfig.delete': 'Deleted host config copy',
  'key.generate': 'Generated key pair',
  'connector.connect': 'Connected Claude', 'connector.disconnect': 'Disconnected Claude', 'connector.settings': 'Changed Claude connector', 'connector.request': 'Claude asked for a change', 'connector.apply': 'Carried out Claude\'s request', 'connector.reject': 'Rejected Claude\'s request', 'connector.suggest': 'Claude suggested', 'settings.access': 'Changed sign-in settings',
  'agent.code': 'Made pairing code', 'agent.pair': 'Paired agent', 'agent.remove': 'Removed agent',
  'error.resolve': 'Resolved errors', 'error.reopen': 'Reopened errors', 'error.delete': 'Deleted errors', 'scheduled.run': 'Ran scheduled job now',
  'tfa.add': 'Added authenticator app', 'tfa.recovery': 'Made recovery codes', 'tfa.remove': 'Removed two-step method', 'tfa.reset': 'Reset two-step sign-in',
  'user.create': 'Added user', 'user.update': 'Edited user', 'user.delete': 'Removed user', 'user.password': 'Set password',
}

export default function Audit() {
  const [area, setArea] = useState('')
  const [failed, setFailed] = useState(false)
  const [text, setText] = useState('')
  const [q, setQ] = useState('')
  useEffect(() => { const t = setTimeout(() => setQ(text), 250); return () => clearTimeout(t) }, [text])
  const params = new URLSearchParams()
  if (area) params.set('action', area)
  if (failed) params.set('failed', '1')
  if (q) params.set('q', q)
  const qs = params.toString()
  const log = usePoll(() => api<AuditEntry[]>('/api/audit?' + qs), 10000, [qs])

  return (
    <div className="stack">
      <div className="page-head">
        <div><h1>Audit log</h1><p>Who changed a job or target, started a backup or restore, or deleted something. Scheduled runs are in Backup history.</p></div>
        <a className="btn" href={'/api/audit?format=csv&' + qs} download><Download size={15} />Export CSV</a>
      </div>
      <div className="row wrap">
        <div style={{ maxWidth: '100%', overflowX: 'auto' }}><Segmented value={area} onChange={setArea} options={AREAS} /></div>
        <label className="row small" style={{ gap: 6 }}><input type="checkbox" checked={failed} onChange={(e) => setFailed(e.target.checked)} />Failed only</label>
        <div className="spacer" />
        <div className="row" style={{ position: 'relative', minWidth: 220, flex: '0 1 280px' }}>
          <Search size={14} className="muted" style={{ position: 'absolute', left: 10 }} />
          <input className="input" style={{ paddingLeft: 30, width: '100%' }} placeholder="Search user, guest, job…" value={text} onChange={(e) => setText(e.target.value)} aria-label="Search the audit log" />
        </div>
      </div>
      <Card flush>
        {!log.data ? <div className="card-body"><Spinner /></div> : log.data.length === 0 ? (
          <Empty icon={<ScrollText size={20} />} title={qs ? 'Nothing matches' : 'Nothing recorded yet'}>
            {qs ? 'Try another filter.' : 'Sign-ins and changes made in Pylon appear here.'}
          </Empty>
        ) : (
          <div style={{ overflowX: 'auto' }}>
            <table className="table">
              <thead><tr><th>When</th><th>Who</th><th>What</th><th>Details</th><th>From</th></tr></thead>
              <tbody>
                {log.data.map((e, i) => (
                  <tr key={e.time + i}>
                    <td className="nowrap" title={dateTime(e.time)}><b>{dateTime(e.time)}</b><div className="muted small">{ago(e.time)}</div></td>
                    <td className="nowrap">{e.user || <span className="muted">—</span>}</td>
                    <td>
                      <div className="row" style={{ gap: 6 }}>
                        {!e.ok && <span className="badge err">failed</span>}
                        <span>{LABELS[e.action] || e.action}</span>
                      </div>
                      {e.object && <div className="small muted ellipsis" style={{ maxWidth: 320 }} title={e.object}>{e.object}</div>}
                    </td>
                    <td className="small" style={{ maxWidth: 420 }}>
                      {e.detail && <div>{e.detail}</div>}
                      {e.error && <div style={{ color: 'var(--err)' }}>{e.error}</div>}
                    </td>
                    <td className="muted small mono nowrap">{e.remote}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {log.data && log.data.length >= 500 && <div className="small muted">Showing the latest 500. Export CSV for everything kept (the last 5,000 entries).</div>}
    </div>
  )
}
