import { useEffect, useState } from 'react'
import { Download, KeyRound, Play, Save, ServerCog, Trash2 } from 'lucide-react'
import { api, HostBackup, S3File, Target } from '../api'
import { useMe } from '../App'
import { ago, bytes, Callout, Card, Confirm, dateTime, Empty, Field, Modal, Segmented, Spinner, until, usePoll, useToast } from '../ui'

const DAILY = /^(\d{1,2}) (\d{1,2}) \* \* \*$/

export default function HostConfig({ go }: { go: (to: string) => void }) {
  const me = useMe()
  const toast = useToast()
  const st = usePoll(() => api<HostBackup>('/api/hostconfig'), 30000)
  const targets = usePoll(() => api<Target[]>('/api/targets'), 0)
  const [f, setF] = useState<HostBackup | null>(null)
  const [dirty, setDirty] = useState(false)
  const [keyKind, setKeyKind] = useState<'key' | 'pass'>('key')
  const [busy, setBusy] = useState('')
  const [err, setErr] = useState('')
  const [newKey, setNewKey] = useState<{ publicKey: string; privateKey: string } | null>(null)
  const [del, setDel] = useState<S3File | null>(null)

  useEffect(() => {
    if (st.data && !dirty) {
      setF({ ...st.data, encryptPassphrase: '', targetId: st.data.targetId || targets.data?.[0]?.id || '' })
      setKeyKind(st.data.hasPassphrase && !st.data.encryptRecipient ? 'pass' : 'key')
    }
  }, [st.data, targets.data])
  if (targets.data && targets.data.length === 0) {
    return <Empty icon={<ServerCog size={22} />} title="Add a backup target first" action={<button className="btn primary" onClick={() => go('backups/targets')}>Add a target</button>}>Host config copies are stored in a backup target, next to your backups.</Empty>
  }
  if (!st.data || !f) return <Spinner />
  const s = st.data
  const can = me.rights.configure
  const set = (p: Partial<HostBackup>) => { setF({ ...f, ...p }); setDirty(true) }
  const daily = DAILY.exec(f.schedule || '')
  const time = daily ? `${daily[2].padStart(2, '0')}:${daily[1].padStart(2, '0')}` : ''

  const save = async () => {
    setBusy('save'); setErr('')
    const body: any = { ...f, extraPaths: (f.extraPaths || []).filter(Boolean) }
    if (keyKind === 'key') body.encryptPassphrase = ''
    else body.encryptRecipient = ''
    if (keyKind === 'pass' && !f.encryptPassphrase && !s.hasPassphrase) body.clearEncryption = true
    try {
      await api('/api/hostconfig', { method: 'PUT', body })
      setDirty(false); toast('ok', 'Host config backup saved'); st.reload()
    } catch (e: any) { setErr(e.message) } finally { setBusy('') }
  }
  const runNow = async (node?: string) => {
    setBusy('run')
    try { await api('/api/hostconfig/run', { body: { node: node || '' } }); toast('ok', 'Host config backup started. Progress is in Backup history.'); setTimeout(st.reload, 3000) } catch (e: any) { toast('err', e.message) } finally { setBusy('') }
  }
  const genKey = async () => {
    try { const k = await api<{ publicKey: string; privateKey: string }>('/api/keys/generate', { method: 'POST' }); setNewKey(k); set({ encryptRecipient: k.publicKey }); setKeyKind('key') } catch (e: any) { toast('err', e.message) }
  }

  const byNode: Record<string, S3File[]> = {}
  for (const c of s.copies || []) (byNode[c.node || ''] ||= []).push(c)
  const nodeNames = [...new Set([...(s.nodes || []), ...Object.keys(byNode)])].sort()
  const configured = s.enabled && !!s.targetId && (!!s.encryptRecipient || !!s.hasPassphrase)

  return (
    <div className="stack" style={{ maxWidth: 1000 }}>
      <div className="page-head">
        <div><h1>Host config backup</h1><p>A daily encrypted copy of each node's own configuration in S3, so a dead node can be rebuilt as it was.</p></div>
        {me.rights.backup && <button className="btn primary" disabled={!!busy || !configured || dirty} title={dirty ? 'Save first' : !configured ? 'Turn it on and save first' : undefined} onClick={() => runNow()}>{busy === 'run' ? <Spinner /> : <Play size={15} />}Back up now</button>}
      </div>

      {s.noAgent && s.noAgent.length > 0 && <Callout tone="warn">{s.noAgent.join(', ')} {s.noAgent.length === 1 ? 'has' : 'have'} no Pylon agent, so {s.noAgent.length === 1 ? 'its' : 'their'} configuration isn't copied. Add one under System → Nodes.</Callout>}
      {s.enabled && !s.hasApiToken && <Callout tone="warn">Scheduled copies need the API token from Settings to find the cluster's nodes. Add it under Settings → API token.</Callout>}

      <Card title="Settings" icon={<ServerCog size={16} />}>
        <div className="stack" style={{ gap: 16 }}>
          <label className="check"><input type="checkbox" checked={f.enabled} disabled={!can} onChange={(e) => set({ enabled: e.target.checked })} /><b>Copy every node's configuration on a schedule</b></label>
          <div className="form-grid">
            <Field label="Target">
              <select className="select input" value={f.targetId} disabled={!can} onChange={(e) => set({ targetId: e.target.value })}>
                {(targets.data || []).map((t) => <option key={t.id} value={t.id}>{t.name}</option>)}
              </select>
            </Field>
            <Field label="Every day at" hint={s.next && !dirty ? `Next ${dateTime(s.next)} (${until(s.next)}), in the node's time zone` : "In the node's time zone"}>
              {daily || !f.schedule ? (
                <input className="input" type="time" value={time} disabled={!can} onChange={(e) => { const [h, m] = e.target.value.split(':'); set({ schedule: `${+m} ${+h} * * *` }) }} />
              ) : (
                <input className="input mono" value={f.schedule} disabled={!can} onChange={(e) => set({ schedule: e.target.value })} title="Cron schedule" />
              )}
            </Field>
            <Field label="Copies to keep per node" hint="Older ones are deleted after each copy">
              <input className="input" type="number" min={1} max={365} value={f.keep} disabled={!can} onChange={(e) => set({ keep: parseInt(e.target.value || '0', 10) })} />
            </Field>
            <div />
            <Field label="Encryption (required)" full hint={keyKind === 'key' ? 'Only the public key is stored on the node. Keep the private key somewhere safe outside the cluster: you need it to read a copy.' : 'Pylon stores the passphrase to encrypt with. Keep a copy outside the cluster.'}>
              <div className="stack" style={{ gap: 8 }}>
                <Segmented value={keyKind} onChange={(v) => { setKeyKind(v); setDirty(true) }} options={[{ value: 'key', label: 'age public key (recommended)' }, { value: 'pass', label: 'Passphrase' }]} />
                {keyKind === 'key' ? (
                  <div className="row" style={{ gap: 8 }}>
                    <input className="input mono" style={{ flex: 1 }} value={f.encryptRecipient || ''} disabled={!can} placeholder="age1…" onChange={(e) => set({ encryptRecipient: e.target.value })} spellCheck={false} />
                    {can && <button className="btn" type="button" onClick={genKey}><KeyRound size={15} />Generate</button>}
                  </div>
                ) : (
                  <input className="input" type="password" value={f.encryptPassphrase || ''} disabled={!can} autoComplete="new-password"
                    placeholder={s.hasPassphrase ? '•••••••• (unchanged)' : 'A long passphrase'} onChange={(e) => set({ encryptPassphrase: e.target.value })} />
                )}
              </div>
            </Field>
            <Field label="Also include" full hint="More files or folders, one absolute path per line (e.g. /opt/scripts). Each file up to 64 MiB, the whole copy up to 1 GiB.">
              <textarea className="input mono" rows={2} value={(f.extraPaths || []).join('\n')} disabled={!can} onChange={(e) => set({ extraPaths: e.target.value.split('\n') })} />
            </Field>
          </div>
          <details className="small">
            <summary className="muted" style={{ cursor: 'pointer' }}>Always included</summary>
            <div className="mono" style={{ columns: 2, marginTop: 8, lineHeight: 1.7 }}>{(s.paths || []).map((p) => <div key={p}>{p}</div>)}</div>
            <div className="muted" style={{ marginTop: 6 }}>Plus Pylon's own settings, the installed package list, the Proxmox version, disk, ZFS and LVM layout, and a restore guide (pylon/RESTORE.md). Missing paths are skipped.</div>
          </details>
          {err && <Callout tone="err">{err}</Callout>}
          {can && <div className="row"><button className="btn primary" disabled={!!busy || !dirty} onClick={save}>{busy === 'save' ? <Spinner /> : <Save size={15} />}Save</button></div>}
        </div>
      </Card>

      <Card title={<>Copies {s.copies ? <span className="small muted" style={{ fontWeight: 400 }}>· {s.copies.length}, {bytes(s.copies.reduce((a, c) => a + c.size, 0))}</span> : null}</>} flush>
        {s.copiesError ? <div className="card-body"><Callout tone="err">{s.copiesError}</Callout></div> : nodeNames.length === 0 || !s.copies?.length ? (
          <div className="card-body small muted">No copies yet.{configured ? ' Click Back up now, or wait for the schedule.' : ' Turn it on, set a key and save, then back up.'}</div>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead><tr><th>Node</th><th>Latest</th><th>Copies</th><th /></tr></thead>
              <tbody>
                {nodeNames.map((n) => {
                  const list = byNode[n] || []
                  const latest = list[0]
                  return (
                    <tr key={n}>
                      <td><b>{n}</b>{s.noAgent?.includes(n) && <div className="small muted">no agent</div>}</td>
                      <td className="small">{latest ? <>{dateTime(latest.time)} <span className="muted">({ago(latest.time)}) · {bytes(latest.size)}</span></> : <span className="muted">none yet</span>}</td>
                      <td className="small">
                        <div className="stack" style={{ gap: 4 }}>
                          {list.map((c) => (
                            <div key={c.key} className="row" style={{ gap: 6 }}>
                              <span className="mono small">{dateTime(c.time)}</span><span className="muted">{bytes(c.size)}</span>
                              {can && <a className="btn sm ghost icon" title="Download (still encrypted)" aria-label="Download" href={`/api/hostconfig/download?key=${encodeURIComponent(c.key)}`}><Download size={13} /></a>}
                              {can && <button className="btn sm ghost icon" title="Delete" aria-label="Delete copy" onClick={() => setDel(c)}><Trash2 size={13} /></button>}
                            </div>
                          ))}
                        </div>
                      </td>
                      <td className="actions">{me.rights.backup && configured && !dirty && s.nodes?.includes(n) && <button className="btn sm" disabled={!!busy} onClick={() => runNow(n)}><Play size={13} />Copy now</button>}</td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      <Card title="Rebuilding a node from a copy">
        <div className="small stack" style={{ gap: 8, lineHeight: 1.6 }}>
          <div>Download the latest copy of the node, then decrypt and unpack it somewhere safe, not over <code>/</code>:</div>
          <pre className="mono small" style={{ margin: 0, whiteSpace: 'pre-wrap', background: 'var(--bg-sunken)', padding: 10, borderRadius: 8 }}>{`age -d -i key.txt pylon-host-<node>-….tar.gz.age | tar -xz -C /root/host-copy`}</pre>
          <div>Reinstall Proxmox VE with the same version, host name and address, copy back the network, hosts, apt and SSH host key files, and import your disks. <b>pylon/RESTORE.md</b> inside the copy walks through each step, including <code>/etc/pve</code> for a single node and for a cluster. Then restore the guests from their S3 backups.</div>
        </div>
      </Card>

      {newKey && (
        <Modal title="Save your private key now" onClose={() => setNewKey(null)} footer={<button className="btn primary" onClick={() => setNewKey(null)}>I've saved it</button>}>
          <div className="stack">
            <Callout tone="warn">This is the only time the private key is shown. Without it, the copies can't be decrypted. Store it outside this cluster (a password manager).</Callout>
            <Field label="Private key"><textarea className="input mono" rows={2} readOnly value={newKey.privateKey} onFocus={(e) => e.target.select()} /></Field>
            <div className="small muted">The public key is filled in. Click Save to use it.</div>
          </div>
        </Modal>
      )}
      {del && (
        <Confirm title="Delete this copy?" danger confirm="Delete" onClose={() => setDel(null)} body={<>The copy of <b>{del.node}</b> from {dateTime(del.time)} is removed from S3.</>}
          onConfirm={async () => { try { await api(`/api/hostconfig?key=${encodeURIComponent(del.key)}`, { method: 'DELETE' }); toast('ok', 'Copy deleted'); st.reload() } catch (e: any) { toast('err', e.message) } }} />
      )}
    </div>
  )
}
