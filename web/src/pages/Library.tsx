import { useEffect, useMemo, useState } from 'react'
import { CloudUpload, Disc3, Download, HardDriveDownload, Package, RefreshCw, Search, Trash2 } from 'lucide-react'
import { api, NodeFiles, S3File, Target } from '../api'
import { useMe } from '../App'
import { useBackupNodes } from './Nodes'
import { bytes, Callout, Card, Confirm, dateTime, Empty, Field, Modal, Segmented, Spinner, usePoll, useToast } from '../ui'

const KIND: Record<string, string> = { iso: 'ISO image', vztmpl: 'Container template' }
const KindIcon = ({ kind }: { kind: string }) => <div className={`guest-icon ${kind}`}>{kind === 'iso' ? <Disc3 size={16} /> : <Package size={16} />}</div>
const libKey = (kind: string, name: string) => `${kind}/${name}`

export default function Library({ go }: { go: (to: string) => void }) {
  const me = useMe()
  const toast = useToast()
  const targets = usePoll(() => api<Target[]>('/api/targets'), 0)
  const [targetId, setTargetId] = useState('')
  useEffect(() => { if (!targetId && targets.data?.length) setTargetId(targets.data[0].id) }, [targets.data])
  const lib = usePoll(() => (targetId ? api<S3File[]>(`/api/library?target=${encodeURIComponent(targetId)}`) : Promise.resolve([] as S3File[])), 0, [targetId])
  const { nodes, hub, canRun } = useBackupNodes()
  const pylonNodes = nodes.filter((n) => canRun(n.node)).map((n) => n.node)
  const [node, setNode] = useState('')
  useEffect(() => { if (!node && hub) setNode(hub) }, [hub])
  const local = usePoll(() => (node ? api<NodeFiles>(`/api/library/local?node=${encodeURIComponent(node)}`) : Promise.resolve(null)), 0, [node])
  const [q, setQ] = useState('')
  const [selLib, setSelLib] = useState<string[]>([])
  const [selLocal, setSelLocal] = useState<string[]>([])
  const [sending, setSending] = useState<S3File[] | null>(null)
  const [deleting, setDeleting] = useState<S3File | null>(null)
  const [busy, setBusy] = useState(false)

  const inLib = useMemo(() => {
    const m: Record<string, S3File> = {}
    for (const f of lib.data || []) m[libKey(f.kind, f.name)] = f
    return m
  }, [lib.data])
  const ql = q.trim().toLowerCase()
  const libList = (lib.data || []).filter((f) => !ql || f.name.toLowerCase().includes(ql))
  const localList = (local.data?.files || []).filter((f) => !ql || f.name.toLowerCase().includes(ql))

  const upload = async () => {
    const files = (local.data?.files || []).filter((f) => selLocal.includes(f.volid))
    setBusy(true)
    try {
      const r = await api<{ runId: string }>('/api/library/upload', { body: { targetId, node, items: files.map((f) => ({ kind: f.kind, name: f.name, storage: f.storage })) } })
      void r; setSelLocal([]); toast('ok', `${files.length === 1 ? `Uploading ${files[0].name}` : `Uploading ${files.length} files`} started. Progress is in Backup history.`)
      setTimeout(lib.reload, 1500)
    } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
  }

  if (targets.data && targets.data.length === 0) {
    return <Empty icon={<Disc3 size={22} />} title="Add an S3 target first" action={<button className="btn primary" onClick={() => go('backups/targets')}>Add a target</button>}>The library lives in an S3 bucket, next to your backups.</Empty>
  }

  return (
    <div className="stack">
      <div className="page-head">
        <div><h1>ISO &amp; template library</h1><p>Install images and container templates kept in S3, checked by SHA-256, ready to send to any node.</p></div>
        <div className="row wrap">
          {(targets.data?.length || 0) > 1 && (
            <select className="select input" style={{ width: 200 }} value={targetId} onChange={(e) => { setTargetId(e.target.value); setSelLib([]) }} aria-label="S3 target">
              {targets.data!.map((t) => <option key={t.id} value={t.id}>{t.name}</option>)}
            </select>
          )}
          <div className="search"><Search size={15} /><input className="input" placeholder="Find a file…" value={q} onChange={(e) => setQ(e.target.value)} /></div>
          <button className="btn" onClick={() => { lib.reload(); local.reload() }}><RefreshCw size={15} />Refresh</button>
        </div>
      </div>

      <Card title={<>In the library {lib.data ? <span className="small muted" style={{ fontWeight: 400 }}>· {lib.data.length} file{lib.data.length === 1 ? '' : 's'}, {bytes(lib.data.reduce((a, f) => a + f.size, 0))}</span> : null}</>} flush
        actions={me.rights.restore && selLib.length > 0 && <button className="btn sm primary" onClick={() => setSending(libList.filter((f) => selLib.includes(f.key)))}><HardDriveDownload size={14} />Send {selLib.length} to a node</button>}>
        {lib.error ? <div className="card-body"><Callout tone="err">{String(lib.error)}</Callout></div> : !lib.data ? <div className="card-body"><Spinner /></div> : libList.length === 0 ? (
          <div className="card-body small muted">{ql ? 'Nothing matches.' : 'The library is empty. Upload ISO images and templates from a node below.'}</div>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead><tr>{me.rights.restore && <th style={{ width: 32 }} />}<th>File</th><th>Size</th><th>From</th><th>Uploaded</th><th>SHA-256</th><th /></tr></thead>
              <tbody>
                {libList.map((f) => (
                  <tr key={f.key}>
                    {me.rights.restore && <td><input type="checkbox" aria-label={`Select ${f.name}`} checked={selLib.includes(f.key)} onChange={(e) => setSelLib(e.target.checked ? [...selLib, f.key] : selLib.filter((k) => k !== f.key))} /></td>}
                    <td><div className="row" style={{ gap: 10 }}><KindIcon kind={f.kind} /><div><b className="lib-name">{f.name}</b><div className="small muted">{KIND[f.kind]}</div></div></div></td>
                    <td className="mono small nowrap">{bytes(f.size)}</td>
                    <td className="small">{f.manifest ? <span className="mono">{f.manifest.node}:{f.manifest.storage}</span> : <span className="muted">—</span>}</td>
                    <td className="small muted nowrap">{dateTime(f.manifest?.created || f.time)}</td>
                    <td className="mono small muted" title={f.manifest?.sha256}>{f.manifest ? f.manifest.sha256.slice(0, 12) + '…' : 'no manifest'}</td>
                    <td className="actions">
                      {me.rights.restore && <button className="btn sm ghost" onClick={() => setSending([f])}><Download size={13} />Send to node</button>}
                      {me.rights.configure && <button className="btn sm ghost icon" title="Delete from the library" aria-label={`Delete ${f.name}`} onClick={() => setDeleting(f)}><Trash2 size={14} /></button>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      <Card flush title={<span className="row wrap" style={{ gap: 10 }}>On a node {pylonNodes.length > 1 && <Segmented value={node} options={pylonNodes.map((n) => ({ value: n, label: n }))} onChange={(n) => { setNode(n); setSelLocal([]) }} />}</span>}
        actions={me.rights.backup && selLocal.length > 0 && <button className="btn sm primary" disabled={busy || !targetId} onClick={upload}>{busy ? <Spinner /> : <CloudUpload size={14} />}Upload {selLocal.length} to the library</button>}>
        {local.error ? <div className="card-body"><Callout tone="err">{String(local.error)}</Callout></div> : !local.data ? <div className="card-body"><Spinner /></div> : localList.length === 0 ? (
          <div className="card-body small muted">{ql ? 'Nothing matches.' : `No ISO images or templates on ${node}'s storages.`}</div>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead><tr>{me.rights.backup && <th style={{ width: 32 }} />}<th>File</th><th>Storage</th><th>Size</th><th>Added</th><th>Library</th></tr></thead>
              <tbody>
                {localList.map((f) => {
                  const l = inLib[libKey(f.kind, f.name)]
                  return (
                    <tr key={f.volid}>
                      {me.rights.backup && <td><input type="checkbox" aria-label={`Select ${f.name}`} checked={selLocal.includes(f.volid)} onChange={(e) => setSelLocal(e.target.checked ? [...selLocal, f.volid] : selLocal.filter((k) => k !== f.volid))} /></td>}
                      <td><div className="row" style={{ gap: 10 }}><KindIcon kind={f.kind} /><div><b className="lib-name">{f.name}</b><div className="small muted">{KIND[f.kind]}</div></div></div></td>
                      <td className="mono small">{f.storage}{local.data!.storages.find((s) => s.storage === f.storage)?.shared ? <span className="muted"> (shared)</span> : null}</td>
                      <td className="mono small nowrap">{bytes(f.size)}</td>
                      <td className="small muted nowrap">{dateTime(f.ctime * 1000)}</td>
                      <td>{!l ? <span className="small muted">not uploaded</span> : l.size === f.size ? <span className="badge ok">in library</span> : <span className="badge warn" title="Same name, different size">differs</span>}</td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {sending && <SendModal files={sending} targetId={targetId} nodes={pylonNodes} defaultNode={node} onClose={() => setSending(null)} onSent={(n) => { setSending(null); setSelLib([]); toast('ok', `Sending to ${n} started. Progress is in Backup history.`); if (n === node) setTimeout(local.reload, 2000) }} />}
      {deleting && (
        <Confirm title={`Delete ${deleting.name} from the library?`} danger confirm="Delete" onClose={() => setDeleting(null)}
          body="It's removed from the S3 bucket. Copies already on nodes stay."
          onConfirm={async () => {
            try { await api(`/api/library?target=${encodeURIComponent(targetId)}&key=${encodeURIComponent(deleting.key)}`, { method: 'DELETE' }); toast('ok', `${deleting.name} deleted from the library`); lib.reload() } catch (e: any) { toast('err', e.message) }
          }} />
      )}
    </div>
  )
}

function SendModal({ files, targetId, nodes, defaultNode, onClose, onSent }: { files: S3File[]; targetId: string; nodes: string[]; defaultNode: string; onClose: () => void; onSent: (node: string) => void }) {
  const [node, setNode] = useState(defaultNode || nodes[0] || '')
  const local = usePoll(() => (node ? api<NodeFiles>(`/api/library/local?node=${encodeURIComponent(node)}`) : Promise.resolve(null)), 0, [node])
  const kinds = [...new Set(files.map((f) => f.kind))]
  const storages = (local.data?.storages || []).filter((s) => kinds.every((k) => s.kinds.includes(k as 'iso' | 'vztmpl')))
  const [storage, setStorage] = useState('')
  useEffect(() => { if (!storages.some((s) => s.storage === storage)) setStorage(storages[0]?.storage || '') }, [local.data])
  const [overwrite, setOverwrite] = useState(false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const already = files.filter((f) => local.data?.files.some((x) => x.storage === storage && x.kind === f.kind && x.name === f.name))
  const total = files.reduce((a, f) => a + f.size, 0)
  const st = storages.find((s) => s.storage === storage)

  const send = async () => {
    setBusy(true); setErr('')
    try {
      await api('/api/library/download', { body: { targetId, node, storage, overwrite, items: files.map((f) => ({ kind: f.kind, name: f.name })) } })
      onSent(node)
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  return (
    <Modal title={files.length === 1 ? <>Send <span className="mono">{files[0].name}</span> to a node</> : `Send ${files.length} files to a node`} onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn primary" disabled={busy || !storage} onClick={send}>{busy ? <Spinner /> : <HardDriveDownload size={15} />}Send {bytes(total)}</button></>}>
      <div className="form-grid">
        <Field label="Node" hint="Nodes with Pylon (this one or an agent)">
          <select className="select input" value={node} onChange={(e) => setNode(e.target.value)}>{nodes.map((n) => <option key={n} value={n}>{n}</option>)}</select>
        </Field>
        <Field label="Storage" hint={st ? `${bytes(st.avail)} free${st.shared ? ' · shared, so every node sees it' : ''}` : kinds.length > 1 ? 'Holds both ISO images and templates' : undefined}>
          {local.data ? (
            <select className="select input" value={storage} onChange={(e) => setStorage(e.target.value)} disabled={!storages.length}>
              {storages.map((s) => <option key={s.storage} value={s.storage}>{s.storage} ({s.type})</option>)}
            </select>
          ) : <Spinner />}
        </Field>
      </div>
      {local.data && !storages.length && <div style={{ marginTop: 12 }}><Callout tone="warn">No storage on {node} takes {kinds.map((k) => KIND[k].toLowerCase() + 's').join(' and ')}. In Proxmox, add that content type to a directory storage such as local.</Callout></div>}
      {st && st.avail > 0 && st.avail < total && <div style={{ marginTop: 12 }}><Callout tone="warn">{storage} has {bytes(st.avail)} free, less than the {bytes(total)} to send.</Callout></div>}
      {already.length > 0 && (
        <div style={{ marginTop: 12 }} className="stack">
          <Callout tone="info">{already.length === 1 ? `${already[0].name} is` : `${already.length} of these files are`} already on {node}:{storage}.</Callout>
          <label className="check"><input type="checkbox" checked={overwrite} onChange={(e) => setOverwrite(e.target.checked)} />Replace {already.length === 1 ? 'it' : 'them'}</label>
        </div>
      )}
      <div className="small muted" style={{ marginTop: 12 }}>The node downloads straight from S3 and checks each file against the SHA-256 recorded when it was uploaded. A file that doesn't match isn't saved.</div>
      {err && <div style={{ marginTop: 12 }}><Callout tone="err">{err}</Callout></div>}
    </Modal>
  )
}
