import { ReactNode, useState } from 'react'
import { AlertTriangle, CheckCircle2, CircleArrowUp, Clock, Download, ExternalLink, History, RefreshCw } from 'lucide-react'
import { api, UpdateStatus } from '../api'
import { useMe } from '../App'
import { ago, bytes, Callout, Card, dateTime, Spinner, until, usePoll, useToast } from '../ui'

const RESULT: Record<string, { label: string; tone: string }> = {
  'up-to-date': { label: 'Up to date', tone: 'ok' },
  available: { label: 'Update available', tone: 'accent' },
  busy: { label: 'Waited for a backup', tone: 'warn' },
  skipped: { label: 'Skipped a failed release', tone: 'warn' },
  updated: { label: 'Updated', tone: 'ok' },
  'rolled-back': { label: 'Rolled back', tone: 'err' },
  error: { label: 'Failed', tone: 'err' },
}

/** Release notes are short Markdown from CHANGELOG.md: headings, bullets, paragraphs. */
export function ReleaseNotes({ text }: { text: string }) {
  const out: ReactNode[] = []
  let list: string[] = []
  const inline = (s: string) => s.split(/(\*\*[^*]+\*\*|`[^`]+`)/g).map((p, i) =>
    p.startsWith('**') ? <b key={i}>{p.slice(2, -2)}</b> : p.startsWith('`') ? <code key={i}>{p.slice(1, -1)}</code> : p)
  const flush = () => {
    if (list.length) out.push(<ul key={out.length} style={{ margin: '4px 0 10px', paddingLeft: 20 }}>{list.map((l, i) => <li key={i}>{inline(l)}</li>)}</ul>)
    list = []
  }
  // Bullets continue on indented lines.
  for (const raw of text.replace(/\r/g, '').split('\n')) {
    const line = raw.trimEnd()
    if (/^\s*[-*] /.test(line)) { list.push(line.replace(/^\s*[-*] /, '')); continue }
    if (/^\s{2,}\S/.test(line) && list.length) { list[list.length - 1] += ' ' + line.trim(); continue }
    flush()
    if (/^#{1,4} /.test(line)) out.push(<div key={out.length} style={{ fontWeight: 650, marginTop: 8 }}>{line.replace(/^#+ /, '')}</div>)
    else if (line.trim()) out.push(<p key={out.length} style={{ margin: '4px 0' }}>{inline(line)}</p>)
  }
  flush()
  return <div className="small" style={{ lineHeight: 1.6 }}>{out}</div>
}

export default function Updates() {
  const me = useMe()
  const toast = useToast()
  const [refresh, setRefresh] = useState(0)
  const st = usePoll(() => api<UpdateStatus>('/api/updates' + (refresh ? '?refresh=1' : '')), 10000, [refresh])
  const [busy, setBusy] = useState(false)
  const s = st.data
  if (!s) return <Spinner />

  const start = async (force = false) => {
    setBusy(true)
    try {
      await api('/api/updates/run', { body: { force } })
      toast('ok', 'Update started. Pylon restarts when it installs; this page reconnects by itself.')
      st.reload()
    } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
  }
  const setAuto = async (enabled: boolean) => {
    try { await api('/api/updates/auto', { method: 'PUT', body: { enabled } }); toast('ok', enabled ? 'Automatic updates on' : 'Automatic updates off'); st.reload() } catch (e: any) { toast('err', e.message) }
  }
  const last = s.lastRun
  const lastTone = last ? RESULT[last.result] || { label: last.result, tone: '' } : null
  const failedIsLatest = s.failed && s.latest?.tag === s.failed

  return (
    <div className="stack" style={{ maxWidth: 900 }}>
      <div className="page-head">
        <div><h1>Updates</h1><p>Pylon {s.current} on {me.node}</p></div>
        <div className="row"><a className="btn" href="#/changelog"><History size={15} />Changelog</a><button className="btn" onClick={() => setRefresh((n) => n + 1)}><RefreshCw size={15} />Check now</button></div>
      </div>

      {!s.release && <Callout tone="info">This is a development build ({s.current}), so it isn't compared with releases or updated automatically.</Callout>}
      {s.latestError && <Callout tone="warn">{s.latestError}</Callout>}
      {s.running && <Callout tone="info"><Spinner /> An update is running now. Pylon restarts when it's installed.</Callout>}
      {failedIsLatest && (
        <Callout tone="err">
          <b>{s.failed} didn't start on this node</b>, so the updater put the previous version back and skips {s.failed} until a newer release.
          {me.rights.configure && s.managed && <> <button className="btn sm" style={{ marginLeft: 8 }} disabled={busy} onClick={() => start(true)}>Try {s.failed} again</button></>}
        </Callout>
      )}

      <Card title="This Pylon">
        <div className="stack" style={{ gap: 12 }}>
          <div className="row wrap" style={{ gap: 10 }}>
            {s.updateAvailable
              ? <span className="badge accent"><CircleArrowUp size={13} />{s.latest!.tag} is available</span>
              : s.latest && s.release ? <span className="badge ok"><CheckCircle2 size={13} />Up to date</span> : null}
            {s.latest && <span className="small muted">Latest release {s.latest.tag}, published {dateTime(s.latest.published)}{s.checked ? ` · checked ${ago(s.checked)}` : ''}</span>}
            <div className="spacer" />
            {s.updateAvailable && me.rights.configure && s.managed && !failedIsLatest && (
              <button className="btn primary" disabled={busy || s.running} onClick={() => start(false)}>{busy ? <Spinner /> : <CircleArrowUp size={15} />}Update to {s.latest!.tag} now</button>
            )}
          </div>
          {s.managed ? (
            <div className="stack" style={{ gap: 6 }}>
              <label className="check">
                <input type="checkbox" checked={!!s.autoUpdate} disabled={!me.rights.configure} onChange={(e) => setAuto(e.target.checked)} />
                Install new releases automatically
              </label>
              <div className="small muted" style={{ paddingLeft: 24 }}>
                {s.autoUpdate
                  ? <><Clock size={12} style={{ verticalAlign: -1 }} /> Next check {s.nextRun ? `${dateTime(s.nextRun)} (${until(s.nextRun)})` : 'daily, 05:15–06:00'}. It waits while a backup or restore runs, checks the download, and rolls back if the new version doesn't start.</>
                  : 'Off. New releases are only installed when you click Update or run pylon-update on the node.'}
              </div>
            </div>
          ) : (
            <div className="small muted">This Pylon wasn't installed with install.sh, so updates aren't managed here. Install a new release the way you installed this one.</div>
          )}
        </div>
      </Card>

      <Card title="Last update check on this node">
        {last ? (
          <div className="row wrap" style={{ gap: 10 }}>
            <span className={`badge ${lastTone!.tone}`}>{last.result === 'rolled-back' || last.result === 'error' ? <AlertTriangle size={12} /> : null}{lastTone!.label}</span>
            <span className="small">{last.message}</span>
            <span className="small muted">{dateTime(last.time)} ({ago(last.time)}){last.check ? ' · check only' : ''}</span>
          </div>
        ) : <div className="small muted">The updater hasn't run on this node yet{s.managed ? '' : ' (or isn’t installed)'}.</div>}
      </Card>

      <Card title="Backups before updates" flush>
        {(s.backups || []).length === 0 ? (
          <div className="card-body small muted">Before each update, the updater backs up Pylon's settings, jobs, history and keys on this node and keeps the newest five. None yet: the first is taken at the next update.</div>
        ) : <>
          <table className="table">
            <thead><tr><th>Taken</th><th>Update</th><th>Size</th><th /></tr></thead>
            <tbody>
              {s.backups!.map((b) => (
                <tr key={b.name}>
                  <td className="small" title={dateTime(b.time)}>{ago(b.time)}</td>
                  <td className="mono small">{b.from} → {b.to}</td>
                  <td className="small muted">{bytes(b.size)}</td>
                  <td className="actions">{me.rights.configure && <a className="btn sm ghost" href={`/api/updates/backups/${encodeURIComponent(b.name)}`} download><Download size={13} />Download</a>}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <div className="card-body small muted" style={{ paddingTop: 8 }}>
            If an update doesn't start, the updater puts the old version and this data back by itself. To restore one by hand: <code>systemctl stop pylon</code>, then <code>tar -xzf &lt;file&gt; -C /var/lib/pylon</code>, then <code>systemctl start pylon</code>. They hold Pylon's secret key, so keep downloads safe.
          </div>
        </>}
      </Card>

      {s.nodes.length > 1 && (
        <Card title="Nodes" flush>
          <table className="table">
            <thead><tr><th>Node</th><th>Version</th><th /></tr></thead>
            <tbody>
              {s.nodes.map((n) => (
                <tr key={n.node}>
                  <td><b>{n.node}</b> <span className="small muted">{n.role === 'hub' ? 'this Pylon' : 'agent'}</span></td>
                  <td className="mono small">{n.version || '—'}</td>
                  <td className="small">{n.behind ? <span className="badge warn">behind {s.latest?.tag}</span> : n.version && s.latest && n.version === s.latest.tag ? <span className="badge ok">current</span> : null}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <div className="card-body small muted" style={{ paddingTop: 8 }}>Each node updates itself with its own daily updater, agents included. A node that's behind usually has automatic updates off, or was busy at its last check.</div>
        </Card>
      )}

      {s.latest?.notes && (
        <Card title={<>What's new in {s.latest.tag}</>} actions={<a className="btn sm ghost" href={s.latest.url} target="_blank" rel="noreferrer"><ExternalLink size={13} />On GitHub</a>}>
          <ReleaseNotes text={s.latest.notes} />
        </Card>
      )}
    </div>
  )
}
