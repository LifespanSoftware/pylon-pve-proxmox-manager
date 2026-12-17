import { ReactNode, useEffect, useRef, useState } from 'react'
import { AlertTriangle, CheckCircle2, Circle, CircleArrowUp, Clock, Download, ExternalLink, History, PauseCircle, RefreshCw, Undo2, XCircle } from 'lucide-react'
import { ASK_UPDATE_KEY } from '../updateBanner'
import { api, KeptVersion, UpdateProgress, UpdateStatus } from '../api'
import { useMe } from '../App'
import { ago, bytes, Callout, Card, Confirm, dateTime, Field, Spinner, until, usePoll, useToast } from '../ui'

const RESULT: Record<string, { label: string; tone: string }> = {
  'up-to-date': { label: 'Up to date', tone: 'ok' },
  available: { label: 'Update available', tone: 'accent' },
  busy: { label: 'Waited for a backup', tone: 'warn' },
  skipped: { label: 'Skipped a failed release', tone: 'warn' },
  updated: { label: 'Updated', tone: 'ok' },
  'rolled-back': { label: 'Rolled back', tone: 'err' },
  'went-back': { label: 'Went back to an earlier version', tone: 'ok' },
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

const STEPS: Record<string, { id: string; label: string }[]> = {
  update: [
    { id: 'check', label: 'Checking it is safe to update' },
    { id: 'download', label: 'Downloading' },
    { id: 'verify', label: 'Checking the download' },
    { id: 'backup', label: 'Backing up settings and data' },
    { id: 'install', label: 'Installing' },
    { id: 'restart', label: 'Restarting Pylon' },
    { id: 'health', label: 'Checking it started' },
  ],
  rollback: [
    { id: 'check', label: 'Checking it is safe to go back' },
    { id: 'backup', label: 'Backing up settings and data' },
    { id: 'install', label: 'Putting the earlier version back' },
    { id: 'restart', label: 'Restarting Pylon' },
    { id: 'health', label: 'Checking it started' },
  ],
}

/** Follows an install (or going back) step by step. While Pylon restarts the
 *  page can't reach it; when the new version answers, the page reloads itself. */
function UpdateWatch({ initial, startVersion, onDone }: { initial?: UpdateProgress; startVersion: string; onDone: () => void }) {
  const [p, setP] = useState<UpdateProgress | undefined>(initial)
  const [lost, setLost] = useState(false)
  const reloaded = useRef(false)
  useEffect(() => {
    let stop = false
    let t: ReturnType<typeof setTimeout>
    const tick = async () => {
      try {
        const r = await api<{ version: string; progress?: UpdateProgress; running?: boolean }>('/api/updates/progress')
        if (stop) return
        setLost(false)
        if (r.progress) setP(r.progress)
        if (r.version !== startVersion && !reloaded.current) {
          // A new version answered: load its page, which shows the result.
          reloaded.current = true
          setTimeout(() => window.location.reload(), 1200)
          return
        }
        if (r.progress?.done && !r.running) { onDone(); return }
      } catch {
        if (!stop) setLost(true)
      }
      t = setTimeout(tick, 1500)
    }
    tick()
    return () => { stop = true; clearTimeout(t) }
  }, [startVersion])
  return <ProgressView p={p} lost={lost} />
}

function ProgressView({ p, lost }: { p?: UpdateProgress; lost?: boolean }) {
  if (!p) return <div className="row small"><Spinner />Starting…</div>
  const steps = STEPS[p.action] || STEPS.update
  const at = steps.findIndex((x) => x.id === p.step)
  const restarting = lost && !p.done
  return (
    <div className="stack" style={{ gap: 12 }}>
      <div className="small"><b>{p.action === 'rollback' ? 'Going back' : 'Updating'} from {p.from || '?'} to {p.to || '?'}</b> · started {ago(p.started)}</div>
      <div className="progress" role="progressbar" aria-valuenow={p.percent} aria-valuemin={0} aria-valuemax={100}>
        <div style={{ width: `${p.done ? 100 : Math.max(3, p.percent)}%`, background: p.done && !p.ok ? 'var(--err)' : undefined }} />
      </div>
      <ol className="steps">
        {steps.map((x, i) => {
          const done = p.done ? (p.ok || i < at) : i < at
          const cur = !p.done && i === at
          const failed = p.done && !p.ok && i === at
          return (
            <li key={x.id} className={done ? 'done' : cur ? 'now' : failed ? 'failed' : ''}>
              {failed ? <XCircle size={16} color="var(--err)" /> : done ? <CheckCircle2 size={16} color="var(--ok)" /> : cur ? <Spinner /> : <Circle size={16} color="var(--text-3)" />}
              {x.label}
            </li>
          )
        })}
      </ol>
      {restarting && <Callout tone="info"><Spinner /> Restarting… this page reconnects by itself.</Callout>}
      {p.done && (p.ok
        ? <Callout tone="info"><CheckCircle2 size={15} color="var(--ok)" /> {p.message || (p.action === 'rollback' ? `Pylon is back on ${p.to}.` : `Pylon is now on ${p.to}.`)}</Callout>
        : <Callout tone="err">{p.message || 'It didn\'t finish.'} Pylon kept or put back the version that was working.</Callout>)}
      {p.log && p.log.length > 0 && <details open={p.done && !p.ok}><summary className="small muted" style={{ cursor: 'pointer' }}>Log</summary><pre className="logbox">{p.log.join('\n')}</pre></details>}
    </div>
  )
}

function zones(): string[] {
  try { return (Intl as any).supportedValuesOf('timeZone') as string[] } catch { return [] }
}

function UpdateTime({ s, onSaved }: { s: UpdateStatus; onSaved: () => void }) {
  const toast = useToast()
  const me = useMe()
  const w = s.when!
  const [time, setTime] = useState(w.time)
  const [zone, setZone] = useState(w.zone || w.nodeZone)
  const [busy, setBusy] = useState(false)
  useEffect(() => { setTime(w.time); setZone(w.zone || w.nodeZone) }, [w.time, w.zone, w.nodeZone])
  const changed = time !== w.time || zone !== (w.zone || w.nodeZone)
  const save = async () => {
    setBusy(true)
    try { await api('/api/updates/schedule', { method: 'PUT', body: { time, zone: zone === w.nodeZone ? '' : zone } }); toast('ok', 'Update time saved'); onSaved() } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
  }
  const list = zones()
  return (
    <div className="row wrap" style={{ gap: 10, paddingLeft: 24, alignItems: 'flex-end' }}>
      <Field label="Start checking at"><input className="input" type="time" value={time} disabled={!me.rights.configure} onChange={(e) => setTime(e.target.value)} style={{ width: 130 }} /></Field>
      <Field label="Time zone">
        <select className="select input" value={zone} disabled={!me.rights.configure} onChange={(e) => setZone(e.target.value)} style={{ minWidth: 220 }}>
          <option value={w.nodeZone}>{w.nodeZone} (the node's)</option>
          {list.filter((z) => z !== w.nodeZone).map((z) => <option key={z} value={z}>{z}</option>)}
        </select>
      </Field>
      {me.rights.configure && changed && <button className="btn primary" disabled={busy || !time} onClick={save}>{busy && <Spinner />}Save time</button>}
      {me.rights.configure && w.time !== '05:15' && !changed && <button className="btn ghost sm" onClick={() => { setTime('05:15'); setZone(w.nodeZone) }}>Back to 05:15</button>}
    </div>
  )
}

function VersionsCard({ s, onGoBack }: { s: UpdateStatus; onGoBack: (v: KeptVersion) => void }) {
  const me = useMe()
  const list = s.versions || []
  return (
    <Card title="Earlier versions" icon={<Undo2 size={16} />} flush>
      {list.length === 0
        ? <div className="card-body small muted">Each update keeps the version it replaced, the newest three. None yet: the first is kept at the next update.</div>
        : <>
          <table className="table">
            <thead><tr><th>Version</th><th>Replaced</th><th>Size</th><th /></tr></thead>
            <tbody>
              {list.map((v) => (
                <tr key={v.version}>
                  <td className="mono small"><b>{v.version}</b></td>
                  <td className="small muted" title={dateTime(v.kept)}>{ago(v.kept)}</td>
                  <td className="small muted">{bytes(v.size)}</td>
                  <td className="actions">
                    {me.rights.configure && s.managed && (
                      <button className="btn sm" disabled={!v.canGoBack || s.running} title={v.why || ''} onClick={() => onGoBack(v)}><Undo2 size={13} />Go back to this version</button>
                    )}
                    {!v.canGoBack && v.why && <div className="small muted" style={{ maxWidth: 280, whiteSpace: 'normal' }}>{v.why}</div>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <div className="card-body small muted" style={{ paddingTop: 8 }}>Going back backs up your data first, then pauses automatic updates so the newer release isn't put straight back. Resume them when you're ready.</div>
        </>}
    </Card>
  )
}

export default function Updates() {
  const me = useMe()
  const toast = useToast()
  const st = usePoll(() => api<UpdateStatus>('/api/updates'), 10000)
  const [checking, setChecking] = useState(false)
  const [busy, setBusy] = useState(false)
  const [watching, setWatching] = useState(false)
  const [goBack, setGoBack] = useState<KeptVersion | null>(null)
  // The update bar's Update now: ask once to install the release it named.
  const [askUpdate, setAskUpdate] = useState(false)
  const s = st.data
  useEffect(() => { if (s?.running) setWatching(true) }, [s?.running])
  useEffect(() => {
    if (!s) return
    let asked: string | null = null
    try { asked = sessionStorage.getItem(ASK_UPDATE_KEY); sessionStorage.removeItem(ASK_UPDATE_KEY) } catch { /* nothing asked */ }
    if (asked && s.updateAvailable && s.latest?.tag === asked && s.managed && me.rights.configure && !s.running) setAskUpdate(true)
  }, [s?.latest?.tag]) // eslint-disable-line react-hooks/exhaustive-deps
  if (!s) return <Spinner />

  const start = async (force = false) => {
    setBusy(true)
    try {
      await api('/api/updates/run', { body: { force } })
      setWatching(true)
    } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
  }
  // Asks GitHub once (the 10-second poll uses the cached answer) and says what it found.
  const checkNow = async () => {
    setChecking(true)
    try {
      const r = await api<UpdateStatus>('/api/updates?refresh=1')
      st.setData(r)
      if (r.latestError) toast('err', r.latestError)
      else if (r.updateAvailable) toast('ok', `${r.latest!.tag} is available`)
      else if (!r.release) toast('info', `Latest release is ${r.latest?.tag || 'unknown'}; this development build isn't compared with it`)
      else toast('ok', `Up to date: ${r.latest?.tag || r.current} is the latest release`)
    } catch (e: any) { toast('err', e.message) } finally { setChecking(false) }
  }
  const resume = async () => {
    try { await api('/api/updates/resume', { method: 'POST' }); toast('ok', 'Automatic updates resumed'); st.reload() } catch (e: any) { toast('err', e.message) }
  }
  // Show the last install's result for a while after it finished (e.g. after the reload).
  const recent = s.progress && s.progress.done && Date.now() - new Date(s.progress.updated).getTime() < 15 * 60 * 1000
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
        <div className="row"><a className="btn" href="#/changelog"><History size={15} />Changelog</a><button className="btn" disabled={checking} onClick={checkNow}>{checking ? <Spinner /> : <RefreshCw size={15} />}Check now</button></div>
      </div>

      {!s.release && <Callout tone="info">This is a development build ({s.current}), so it isn't compared with releases or updated automatically.</Callout>}
      {s.latestError && <Callout tone="warn">{s.latestError}</Callout>}
      {s.hold && (
        <Callout tone="warn">
          <PauseCircle size={15} /> Automatic updates are paused: {s.hold}
          {me.rights.configure && <button className="btn sm" style={{ marginLeft: 8 }} onClick={resume}>Resume automatic updates</button>}
        </Callout>
      )}
      {watching
        ? <Card title={s.progress?.action === 'rollback' ? 'Going back' : 'Updating'}><UpdateWatch initial={s.progress && !s.progress.done ? s.progress : undefined} startVersion={s.current} onDone={() => { setWatching(false); st.reload() }} /></Card>
        : recent ? <Card title={s.progress!.ok ? (s.progress!.action === 'rollback' ? 'Went back' : 'Update finished') : (s.progress!.action === 'rollback' ? "Going back didn't work" : "The update didn't work")}><ProgressView p={s.progress} /></Card>
        : null}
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
                  ? <><Clock size={12} style={{ verticalAlign: -1 }} /> {s.when?.describe || 'Daily, 05:15–06:00'}. Next check {s.nextRun ? `${dateTime(s.nextRun)} (${until(s.nextRun)})` : 'soon'}. It waits while a backup or restore runs, checks the download, and rolls back if the new version doesn't start.</>
                  : 'Off. New releases are only installed when you click Update or run pylon-update on the node.'}
              </div>
              {s.when && <UpdateTime s={s} onSaved={st.reload} />}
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

      {s.managed && <VersionsCard s={s} onGoBack={setGoBack} />}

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
      {askUpdate && s.latest && <Confirm title={`Update to ${s.latest.tag} now?`} confirm={`Update to ${s.latest.tag}`}
        body={<>Pylon backs up its settings, installs {s.latest.tag} and restarts; this page follows each step and reconnects by itself. If the new version doesn't start, the previous one is put back.</>}
        onConfirm={async () => { setAskUpdate(false); await start(false) }} onClose={() => setAskUpdate(false)} />}
      {goBack && <Confirm title={`Go back to ${goBack.version}?`} confirm={`Go back to ${goBack.version}`} danger
        body={<>Pylon backs up your data, puts {goBack.version} back and restarts; this page follows it and reloads. Automatic updates pause until you resume them.</>}
        onClose={() => setGoBack(null)} onConfirm={async () => {
          try { await api('/api/updates/rollback', { body: { version: goBack.version } }); setWatching(true) } catch (e: any) { toast('err', e.message) }
        }} />}
    </div>
  )
}
