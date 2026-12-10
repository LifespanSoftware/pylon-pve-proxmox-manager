import { useEffect, useState } from 'react'
import { Bug, CheckCircle2, Globe, RotateCcw, Search, Server, Timer, Trash2 } from 'lucide-react'
import { api } from '../api'
import { useMe } from '../App'
import { ago, Callout, Card, Confirm, dateTime, Drawer, Empty, Segmented, Spinner, usePoll, useToast } from '../ui'

export interface ErrorGroup {
  id: string; source: 'server' | 'job' | 'browser'; where?: string; message: string; stack?: string
  count: number; firstSeen: string; lastSeen: string; resolved: boolean; resolvedAt?: string; resolvedBy?: string
  reopened?: number; reopenedAt?: string; samples?: { time: string; detail?: string; user?: string }[]
}

const SOURCES = [
  { value: '', label: 'All' },
  { value: 'server', label: 'Server' },
  { value: 'job', label: 'Background' },
  { value: 'browser', label: 'Browser' },
]
const SOURCE_ICON = { server: Server, job: Timer, browser: Globe }
const SOURCE_LABEL = { server: 'Server', job: 'Background', browser: 'Browser' }

export default function Errors() {
  const me = useMe()
  const toast = useToast()
  const [status, setStatus] = useState<'open' | 'resolved' | 'all'>('open')
  const [source, setSource] = useState('')
  const [text, setText] = useState('')
  const [q, setQ] = useState('')
  const [open, setOpen] = useState<string | null>(null)
  const [sel, setSel] = useState<string[]>([])
  const [del, setDel] = useState(false)
  useEffect(() => { const t = setTimeout(() => setQ(text), 250); return () => clearTimeout(t) }, [text])
  const qs = new URLSearchParams({ status, source, q }).toString()
  const list = usePoll(() => api<{ groups: ErrorGroup[]; open: number; reopened: number }>('/api/errors?' + qs), 15000, [qs])
  useEffect(() => setSel([]), [qs])
  const groups = list.data?.groups || []
  const canChange = me.rights.configure

  const resolve = async (ids: string[], resolved = true) => {
    try {
      const r = await api<{ changed: number }>('/api/errors/resolve', { body: { ids, resolved } })
      toast('ok', resolved ? `${r.changed} marked resolved` : `${r.changed} reopened`)
      setSel([]); list.reload()
    } catch (e: any) { toast('err', e.message) }
  }

  return (
    <div className="stack">
      <div className="page-head">
        <div><h1>Errors</h1><p>Pylon's own errors, from the server, background work and your browser, grouped so each fault shows once. Resolve one when it's fixed: it reopens by itself if it happens again.</p></div>
      </div>
      {list.error && <Callout tone="err">{list.error}</Callout>}
      <div className="row wrap">
        <Segmented value={status} onChange={setStatus} options={[{ value: 'open', label: `Open${list.data ? ` (${list.data.open})` : ''}` }, { value: 'resolved', label: 'Resolved' }, { value: 'all', label: 'All' }]} />
        <div style={{ maxWidth: '100%', overflowX: 'auto' }}><Segmented value={source} onChange={setSource} options={SOURCES} /></div>
        <div className="spacer" />
        <div className="row" style={{ position: 'relative', minWidth: 200, flex: '0 1 280px' }}>
          <Search size={14} className="muted" style={{ position: 'absolute', left: 10 }} />
          <input className="input" style={{ paddingLeft: 30, width: '100%' }} placeholder="Search errors…" value={text} onChange={(e) => setText(e.target.value)} aria-label="Search errors" />
        </div>
      </div>
      {canChange && sel.length > 0 && (
        <div className="row wrap">
          <span className="small muted">{sel.length} selected</span>
          {status !== 'resolved' && <button className="btn sm" onClick={() => resolve(sel)}><CheckCircle2 size={14} />Mark resolved</button>}
          {status !== 'open' && <button className="btn sm" onClick={() => resolve(sel, false)}><RotateCcw size={14} />Reopen</button>}
          <button className="btn sm danger" onClick={() => setDel(true)}><Trash2 size={14} />Delete</button>
        </div>
      )}
      <Card flush>
        {!list.data ? <div className="card-body"><Spinner /></div> : groups.length === 0 ? (
          <Empty icon={<Bug size={20} />} title={status === 'open' ? 'No open errors' : 'Nothing here'}>{status === 'open' ? 'Nothing has gone wrong that hasn\'t been resolved.' : 'No errors match.'}</Empty>
        ) : (
          <div style={{ overflowX: 'auto' }}>
            <table className="table">
              <thead><tr>
                {canChange && <th style={{ width: 32 }}><input type="checkbox" aria-label="Select all" checked={sel.length === groups.length} onChange={(e) => setSel(e.target.checked ? groups.map((g) => g.id) : [])} /></th>}
                <th>Error</th><th>Count</th><th>First seen</th><th>Last seen</th><th />
              </tr></thead>
              <tbody>
                {groups.map((g) => {
                  const Icon = SOURCE_ICON[g.source] || Bug
                  return (
                    <tr key={g.id} style={{ cursor: 'pointer' }} onClick={() => setOpen(g.id)}>
                      {canChange && <td onClick={(e) => e.stopPropagation()}><input type="checkbox" aria-label="Select" checked={sel.includes(g.id)} onChange={(e) => setSel(e.target.checked ? [...sel, g.id] : sel.filter((x) => x !== g.id))} /></td>}
                      <td style={{ maxWidth: 520 }}>
                        <div className="row" style={{ gap: 8, alignItems: 'flex-start' }}>
                          <Icon size={15} className="muted" style={{ marginTop: 2, flex: 'none' }} aria-label={SOURCE_LABEL[g.source]} />
                          <div style={{ minWidth: 0 }}>
                            <div className="ellipsis"><b>{g.message}</b></div>
                            <div className="small muted ellipsis">{SOURCE_LABEL[g.source]}{g.where ? ' · ' + g.where : ''}
                              {g.resolved ? <span className="badge ok" style={{ marginLeft: 6 }}>resolved</span> : g.reopened ? <span className="badge warn" style={{ marginLeft: 6 }}>reopened</span> : null}
                            </div>
                          </div>
                        </div>
                      </td>
                      <td><span className="badge">{g.count}×</span></td>
                      <td className="small muted" title={dateTime(g.firstSeen)}>{ago(g.firstSeen)}</td>
                      <td className="small" title={dateTime(g.lastSeen)}>{ago(g.lastSeen)}</td>
                      <td className="actions" onClick={(e) => e.stopPropagation()}>
                        {canChange && (g.resolved
                          ? <button className="btn sm ghost" onClick={() => resolve([g.id], false)}><RotateCcw size={13} />Reopen</button>
                          : <button className="btn sm" onClick={() => resolve([g.id])}><CheckCircle2 size={13} />Resolve</button>)}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {open && <ErrorDrawer id={open} canChange={canChange} onClose={() => setOpen(null)} onResolve={(r) => { resolve([open], r); setOpen(null) }} />}
      {del && <Confirm danger title={`Delete ${sel.length} error${sel.length === 1 ? '' : 's'}?`} confirm="Delete" onClose={() => setDel(false)}
        body="They're forgotten, with their counts and history. If one happens again it starts as new. To keep the history, mark them resolved instead."
        onConfirm={async () => { try { await api('/api/errors/delete', { body: { ids: sel } }); toast('ok', 'Deleted'); setSel([]); list.reload() } catch (e: any) { toast('err', e.message) } }} />}
    </div>
  )
}

function ErrorDrawer({ id, canChange, onClose, onResolve }: { id: string; canChange: boolean; onClose: () => void; onResolve: (resolved: boolean) => void }) {
  const g = usePoll(() => api<ErrorGroup>('/api/errors/' + id), 0, [id])
  const d = g.data
  return (
    <Drawer onClose={onClose} head={<div style={{ minWidth: 0 }}><div className="small muted">{d ? SOURCE_LABEL[d.source] + (d.where ? ' · ' + d.where : '') : ''}</div><b className="ellipsis" style={{ display: 'block' }}>{d?.message || 'Error'}</b></div>}>
      {g.error ? <Callout tone="err">{g.error}</Callout> : !d ? <Spinner /> : (
        <div className="stack" style={{ gap: 14 }}>
          <div className="row wrap" style={{ gap: 8 }}>
            {d.resolved ? <span className="badge ok">Resolved {ago(d.resolvedAt)}{d.resolvedBy ? ' by ' + d.resolvedBy : ''}</span>
              : d.reopened ? <span className="badge warn">Reopened {ago(d.reopenedAt)}{d.reopened > 1 ? ` (${d.reopened} times)` : ''}</span>
              : <span className="badge err">Open</span>}
            <span className="badge">{d.count} time{d.count === 1 ? '' : 's'}</span>
            <div className="spacer" />
            {canChange && (d.resolved ? <button className="btn sm" onClick={() => onResolve(false)}><RotateCcw size={14} />Reopen</button>
              : <button className="btn sm primary" onClick={() => onResolve(true)}><CheckCircle2 size={14} />Mark resolved</button>)}
          </div>
          <table className="table"><tbody>
            <tr><td className="muted">First seen</td><td>{dateTime(d.firstSeen)}</td></tr>
            <tr><td className="muted">Last seen</td><td>{dateTime(d.lastSeen)}</td></tr>
          </tbody></table>
          <div>
            <div className="small" style={{ fontWeight: 600, marginBottom: 6 }}>Message</div>
            <pre className="mono small" style={{ whiteSpace: 'pre-wrap', wordBreak: 'break-word', margin: 0, padding: 10, background: 'var(--bg-sunken)', borderRadius: 8 }}>{d.message}</pre>
          </div>
          {d.stack && <div>
            <div className="small" style={{ fontWeight: 600, marginBottom: 6 }}>Stack (newest)</div>
            <pre className="mono small" style={{ whiteSpace: 'pre', overflowX: 'auto', margin: 0, padding: 10, maxHeight: 360, background: 'var(--bg-sunken)', borderRadius: 8 }}>{d.stack}</pre>
          </div>}
          {(d.samples || []).length > 0 && <div>
            <div className="small" style={{ fontWeight: 600, marginBottom: 6 }}>Latest occurrences</div>
            <table className="table"><tbody>
              {d.samples!.map((s, i) => (
                <tr key={i}><td className="small" style={{ whiteSpace: 'nowrap' }}>{dateTime(s.time)}</td><td className="small muted" style={{ wordBreak: 'break-word' }}>{[s.detail, s.user].filter(Boolean).join(' · ')}</td></tr>
              ))}
            </tbody></table>
          </div>}
        </div>
      )}
    </Drawer>
  )
}
