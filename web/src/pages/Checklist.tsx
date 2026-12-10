import { useMemo, useState } from 'react'
import { Bot, CheckCircle2, CircleDashed, ClipboardCheck, Play, XCircle } from 'lucide-react'
import { api, ChecklistLine } from '../api'
import { useMe } from '../App'
import { ago, Card, dateTime, Empty, Modal, Spinner, usePoll, useToast } from '../ui'

interface ChecklistResp { lines: ChecklistLine[]; counts: Record<string, number>; version: string; lastRun?: string }

const ICON = { pass: <CheckCircle2 size={18} color="var(--ok)" />, fail: <XCircle size={18} color="var(--err)" />, open: <CircleDashed size={18} color="var(--text-3)" /> }

export default function Checklist() {
  const me = useMe()
  const toast = useToast()
  const st = usePoll(() => api<ChecklistResp>('/api/checklist'), 60000)
  const [running, setRunning] = useState(false)
  const [failing, setFailing] = useState<ChecklistLine | null>(null)
  const [note, setNote] = useState('')
  const can = me.rights.configure
  const groups = useMemo(() => {
    const g: { version: string; lines: ChecklistLine[] }[] = []
    for (const l of st.data?.lines || []) {
      let cur = g[g.length - 1]
      if (!cur || cur.version !== l.version) g.push((cur = { version: l.version, lines: [] }))
      cur.lines.push(l)
    }
    return g
  }, [st.data])

  const mark = async (l: ChecklistLine, m: 'pass' | 'fail' | '', n = '') => {
    try { await api('/api/checklist/mark', { body: { id: l.id, mark: m, note: n } }); st.reload() } catch (e: any) { toast('err', e.message) }
  }
  const run = async () => {
    setRunning(true)
    try {
      const r = await api<{ results: { ok: boolean; pending?: boolean }[] }>('/api/checklist/run', { body: {} })
      const bad = r.results.filter((x) => !x.ok && !x.pending).length
      toast(bad ? 'err' : 'ok', r.results.length ? `${r.results.length - bad} of ${r.results.length} automatic checks passed` : 'No automatic checks yet')
      st.reload()
    } catch (e: any) { toast('err', e.message) } finally { setRunning(false) }
  }
  const c = st.data?.counts || {}
  return (
    <div className="stack" style={{ maxWidth: 1000 }}>
      <div className="page-head">
        <div><h1>Checklist</h1><p>Every "Try it" line from the changelog. Try each one, then mark it. Claude can check lines through the connector too, and its automatic checks run every morning at 07:00.</p></div>
        {can && <button className="btn" disabled={running} onClick={run}>{running ? <Spinner /> : <Play size={14} />}Run automatic checks</button>}
      </div>
      {st.data && <div className="row small muted wrap">
        <span>{c.pass || 0} passed</span>·<span style={c.fail ? { color: 'var(--err)' } : undefined}>{c.fail || 0} failed</span>·<span>{c.open || 0} to try</span>
        {st.data.lastRun && <>·<span title={dateTime(st.data.lastRun)}>automatic checks ran {ago(st.data.lastRun)}</span></>}
      </div>}
      {!st.data ? <Spinner /> : !groups.length ? <Empty icon={<ClipboardCheck size={28} />} title="Nothing to try">This Pylon's changelog has no "Try it" lines.</Empty> : groups.map((g) => (
        <Card key={g.version} title={g.version === 'Unreleased' ? 'Not released yet' : 'Version ' + g.version} icon={<ClipboardCheck size={16} />} flush>
          {g.lines.map((l) => (
            <div key={l.id} className="check-line">
              <div className="check-state">{ICON[l.state]}</div>
              <div className="check-body">
                <div className="check-text">{l.text}</div>
                {l.mark && <div className="small muted">{l.mark.mark === 'pass' ? 'Passed' : 'Failed'} by {l.mark.by} {ago(l.mark.at)}{l.mark.note ? `: ${l.mark.note}` : ''}{l.changed ? ' (the line has changed since)' : ''}</div>}
                {l.claude && <div className="small muted"><Bot size={12} /> Claude found it {l.claude.mark === 'pass' ? 'working' : 'not working'} {ago(l.claude.at)}{l.claude.note ? `: ${l.claude.note}` : ''}</div>}
                {l.check && <div className="small muted">
                  Automatic check{l.check.covers === 'part' ? ' (covers part of it' + (l.check.byHand ? `; by hand: ${l.check.byHand}` : '') + ')' : ''}:{' '}
                  {!l.check.last ? 'not run yet' : l.check.last.pending ? 'waiting' : <span style={{ color: l.check.last.ok ? 'var(--ok)' : 'var(--err)' }}>{l.check.last.ok ? 'passed' : 'failed'} {ago(l.check.last.at)}{l.check.last.message ? ` – ${l.check.last.message}` : ''}</span>}
                </div>}
              </div>
              {can && <div className="check-actions">
                <button className={'btn sm' + (l.mark?.mark === 'pass' ? ' primary' : '')} onClick={() => mark(l, l.mark?.mark === 'pass' ? '' : 'pass')}>Pass</button>
                <button className={'btn sm' + (l.mark?.mark === 'fail' ? ' danger' : '')} onClick={() => { if (l.mark?.mark === 'fail') mark(l, ''); else { setNote(''); setFailing(l) } }}>Fail</button>
              </div>}
            </div>
          ))}
        </Card>
      ))}
      {failing && <Modal title="What went wrong?" onClose={() => setFailing(null)}
        footer={<><button className="btn" onClick={() => setFailing(null)}>Cancel</button><button className="btn danger" onClick={() => { mark(failing, 'fail', note); setFailing(null) }}>Mark failed</button></>}>
        <div className="stack">
          <div className="small">{failing.text}</div>
          <textarea className="input" rows={3} autoFocus value={note} onChange={(e) => setNote(e.target.value)} placeholder="What you saw (optional)" />
        </div>
      </Modal>}
    </div>
  )
}
