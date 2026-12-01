import { useState } from 'react'
import { History } from 'lucide-react'
import { api } from '../api'
import { Card, Spinner, usePoll } from '../ui'
import { ReleaseNotes } from './Updates'

interface Entry { version: string; date?: string; notes: string; current: boolean }

const fmtDate = (d?: string) => (d ? new Date(d + 'T12:00:00Z').toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' }) : '')

/** The changelog built into this Pylon: what changed in each version. */
export default function Changelog() {
  const cl = usePoll(() => api<{ version: string; entries: Entry[] }>('/api/changelog'), 0)
  const [open, setOpen] = useState<Record<string, boolean>>({})
  if (!cl.data) return <Spinner />
  const curIdx = cl.data.entries.findIndex((e) => e.current)
  const isOpen = (e: Entry, i: number) => open[e.version] ?? (i === 0 || e.current || (curIdx >= 0 && i < curIdx))
  return (
    <div className="stack" style={{ maxWidth: 900 }}>
      <div className="page-head">
        <div><h1>Changelog</h1><p>What changed in each version of Pylon. You're on {cl.data.version}.</p></div>
      </div>
      {cl.data.entries.map((e, i) => (
        <Card key={e.version} icon={<History size={16} className="muted" />}
          title={<span className="row wrap" style={{ gap: 8 }}>
            {e.version === 'Unreleased' ? 'Not released yet' : e.version}
            {e.date && <span className="small muted" style={{ fontWeight: 400 }}>{fmtDate(e.date)}</span>}
            {e.current && <span className="badge ok">You're on this version</span>}
            {curIdx >= 0 && i < curIdx && e.version !== 'Unreleased' && <span className="badge accent">Newer</span>}
          </span>}
          actions={<button className="btn sm ghost" onClick={() => setOpen({ ...open, [e.version]: !isOpen(e, i) })}>{isOpen(e, i) ? 'Hide' : 'Show'}</button>}>
          {isOpen(e, i) ? <ReleaseNotes text={e.notes} /> : <div className="small muted">{e.notes.split('\n').find((l) => /^\s*- /.test(l))?.replace(/^\s*- /, '').replace(/\*\*/g, '').slice(0, 140) || ''}…</div>}
        </Card>
      ))}
    </div>
  )
}
