import { Fragment, useMemo, useState } from 'react'
import { CloudUpload, ExternalLink, Play, Power, RotateCcw, Search, Server, Square } from 'lucide-react'
import { api, Backup, pve, Resource, Target, targetWhere, VzdumpOption } from '../api'
import { useMe, useResources } from '../App'
import { AreaChart, bytes, Card, Confirm, Drawer, duration, Empty, GuestIcon, Meter, Modal, pct, Segmented, Spinner, StatusBadge, Tags, useToast, usePoll, dateTime, Field } from '../ui'
import { OptionsEditor, RestoreModal, VerifyBadge } from './Backups'
import { useBackupNodes } from './Nodes'

type Filter = 'all' | 'running' | 'stopped'

export default function Guests({ selected, go }: { selected?: string; go: (to: string) => void }) {
  const { resources } = useResources()
  const [q, setQ] = useState('')
  const [filter, setFilter] = useState<Filter>('all')
  const [node, setNode] = useState('')
  const nodes = resources.filter((r) => r.type === 'node').map((n) => n.node)
  const guests = useMemo(
    () =>
      resources
        .filter((r) => r.type === 'qemu' || r.type === 'lxc')
        .filter((g) => filter === 'all' || (filter === 'running' ? g.status === 'running' : g.status !== 'running'))
        .filter((g) => !node || g.node === node)
        .filter((g) => !q || `${g.vmid} ${g.name} ${g.tags || ''}`.toLowerCase().includes(q.toLowerCase()))
        .sort((a, b) => (a.vmid || 0) - (b.vmid || 0)),
    [resources, q, filter, node],
  )
  const sel = resources.find((r) => (r.type === 'qemu' || r.type === 'lxc') && String(r.vmid) === selected)

  return (
    <div className="stack">
      <div className="page-head">
        <div>
          <h1>Virtual machines</h1>
          <p>VMs and containers across the cluster</p>
        </div>
        <div className="row wrap">
          <div className="search"><Search size={15} /><input className="input" placeholder="Search name, ID or tag…" value={q} onChange={(e) => setQ(e.target.value)} /></div>
          <select className="select input" style={{ width: 140 }} value={node} onChange={(e) => setNode(e.target.value)} aria-label="Node">
            <option value="">All nodes</option>
            {nodes.map((n) => <option key={n}>{n}</option>)}
          </select>
          <Segmented<Filter> value={filter} onChange={setFilter} options={[{ value: 'all', label: 'All' }, { value: 'running', label: 'Running' }, { value: 'stopped', label: 'Stopped' }]} />
        </div>
      </div>

      <Card flush>
        {guests.length === 0 ? (
          <Empty icon={<Server size={20} />} title="No guests match">Try another filter or search.</Empty>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr><th>Name</th><th>Status</th><th>Node</th><th className="col-meter">CPU</th><th className="col-meter">Memory</th><th>Disk</th><th>Uptime</th><th /></tr>
              </thead>
              <tbody>
                {guests.map((g) => (
                  <tr key={g.id} className={`clickable ${sel?.id === g.id ? 'selected' : ''}`} onClick={() => go(`guests/${g.vmid}`)}>
                    <td>
                      <div className="guest-name">
                        <GuestIcon type={g.type} />
                        <div>
                          {g.name}
                          <div className="small muted" style={{ fontWeight: 400 }}>{g.vmid} · {g.type === 'qemu' ? 'VM' : 'Container'}{g.template ? ' · template' : ''} <Tags tags={g.tags} /></div>
                        </div>
                      </div>
                    </td>
                    <td><StatusBadge status={g.status} /></td>
                    <td className="muted">{g.node}</td>
                    <td className="col-meter">{g.status === 'running' ? <Meter value={(g.cpu || 0) * 100} detail={`${((g.cpu || 0) * 100).toFixed(0)}% of ${g.maxcpu}`} /> : <span className="muted">–</span>}</td>
                    <td className="col-meter">{g.status === 'running' ? <Meter value={pct(g.mem, g.maxmem)} detail={bytes(g.mem, 1)} /> : <span className="muted">{bytes(g.maxmem, 0)}</span>}</td>
                    <td className="muted nowrap">{bytes(g.maxdisk, 0)}</td>
                    <td className="muted nowrap">{g.status === 'running' ? duration(g.uptime) : '–'}</td>
                    <td className="actions" onClick={(e) => e.stopPropagation()}><PowerButtons g={g} compact /></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {sel && <GuestDrawer g={sel} onClose={() => go('guests')} />}
    </div>
  )
}

function PowerButtons({ g, compact }: { g: Resource; compact?: boolean }) {
  const toast = useToast()
  const { reload } = useResources()
  const [confirm, setConfirm] = useState<string | null>(null)
  const [busy, setBusy] = useState('')
  if (g.template) return null
  const act = async (action: string) => {
    setBusy(action)
    try {
      await pve(`/nodes/${g.node}/${g.type}/${g.vmid}/status/${action}`, { method: 'POST' })
      toast('ok', `${action[0].toUpperCase() + action.slice(1)} sent to ${g.name}`)
      setTimeout(reload, 800)
    } catch (e: any) {
      toast('err', e.message)
    } finally {
      setBusy('')
    }
  }
  const cls = compact ? 'btn sm icon ghost' : 'btn'
  return (
    <div className="row" style={{ justifyContent: 'flex-end', gap: compact ? 2 : 8 }}>
      {g.status !== 'running' ? (
        <button className={cls} title="Start" onClick={() => act('start')} disabled={!!busy}>{busy === 'start' ? <Spinner /> : <Play size={15} color="var(--ok)" />}{!compact && 'Start'}</button>
      ) : (
        <>
          <button className={cls} title="Shut down" onClick={() => setConfirm('shutdown')} disabled={!!busy}>{busy === 'shutdown' ? <Spinner /> : <Power size={15} />}{!compact && 'Shut down'}</button>
          <button className={cls} title="Reboot" onClick={() => setConfirm('reboot')} disabled={!!busy}><RotateCcw size={15} />{!compact && 'Reboot'}</button>
          {!compact && <button className="btn danger" title="Stop (hard)" onClick={() => setConfirm('stop')} disabled={!!busy}><Square size={14} />Stop</button>}
        </>
      )}
      {confirm && (
        <Confirm
          title={`${confirm[0].toUpperCase() + confirm.slice(1)} ${g.name}?`}
          body={confirm === 'stop' ? <>This pulls the virtual power plug on <b>{g.vmid} {g.name}</b>. Unsaved data inside the guest is lost.</> : <>Send <b>{confirm}</b> to {g.vmid} {g.name}?</>}
          confirm={confirm[0].toUpperCase() + confirm.slice(1)}
          danger={confirm === 'stop'}
          onConfirm={() => act(confirm)}
          onClose={() => setConfirm(null)}
        />
      )}
    </div>
  )
}

function GuestDrawer({ g, onClose }: { g: Resource; onClose: () => void }) {
  const me = useMe()
  const { canRun, loaded } = useBackupNodes()
  const [tf, setTf] = useState<'hour' | 'day' | 'week'>('hour')
  const rrd = usePoll(() => pve<any[]>(`/nodes/${g.node}/${g.type}/${g.vmid}/rrddata?timeframe=${tf}&cf=AVERAGE`), 30000, [g.id, tf])
  const cfg = usePoll(() => pve<Record<string, any>>(`/nodes/${g.node}/${g.type}/${g.vmid}/config`), 0, [g.id])
  const pts = (rrd.data || []).filter((p) => p.cpu !== undefined)
  const [backupNow, setBackupNow] = useState(false)
  const consoleUrl = `https://${location.hostname}:8006/?console=${g.type === 'qemu' ? 'kvm' : 'lxc'}&novnc=1&vmid=${g.vmid}&vmname=${encodeURIComponent(g.name || '')}&node=${g.node}`

  return (
    <Drawer
      onClose={onClose}
      head={
        <div className="guest-name" style={{ fontSize: 16 }}>
          <GuestIcon type={g.type} />
          <div>
            {g.name} <span className="muted" style={{ fontWeight: 400 }}>#{g.vmid}</span>
            <div className="row small" style={{ fontWeight: 400, marginTop: 2 }}><StatusBadge status={g.status} /><span className="muted">{g.node} · {g.type === 'qemu' ? 'Virtual machine' : 'LXC container'}</span></div>
          </div>
        </div>
      }
    >
      <div className="row wrap">
        <PowerButtons g={g} />
        <div className="spacer" />
        {!me.demo && <a className="btn" href={consoleUrl} target="_blank" rel="noreferrer"><ExternalLink size={15} />Console</a>}
        {me.rights.backup && <button className="btn primary" disabled={loaded && !canRun(g.node)} title={loaded && !canRun(g.node) ? `No Pylon on ${g.node}: add an agent under Nodes` : undefined} onClick={() => setBackupNow(true)}><CloudUpload size={15} />Back up to S3</button>}
      </div>

      <div className="grid g3">
        <div className="card stat"><div className="stat-label">CPU</div><div className="stat-value" style={{ fontSize: 20 }}>{((g.cpu || 0) * 100).toFixed(0)}<small>% of {g.maxcpu} vCPU</small></div></div>
        <div className="card stat"><div className="stat-label">Memory</div><div className="stat-value" style={{ fontSize: 20 }}>{bytes(g.mem)}<small>/ {bytes(g.maxmem, 0)}</small></div></div>
        <div className="card stat"><div className="stat-label">Uptime</div><div className="stat-value" style={{ fontSize: 20 }}>{g.status === 'running' ? duration(g.uptime) : '–'}</div></div>
      </div>

      <Card title="Performance" actions={<Segmented value={tf} onChange={setTf} options={[{ value: 'hour', label: 'Hour' }, { value: 'day', label: 'Day' }, { value: 'week', label: 'Week' }]} />}>
        <div className="stack">
          <AreaChart max={1} format={(v) => `${(v * 100).toFixed(0)}%`} series={[
            { values: pts.map((p) => p.cpu), color: 'var(--chart-1)', label: 'CPU' },
            { values: pts.map((p) => (p.mem || 0) / (p.maxmem || 1)), color: 'var(--chart-2)', label: 'Memory' },
          ]} />
          <AreaChart height={80} format={(v) => bytes(v) + '/s'} series={[
            { values: pts.map((p) => p.netin || 0), color: 'var(--chart-1)', label: 'Net in' },
            { values: pts.map((p) => p.netout || 0), color: 'var(--chart-2)', label: 'Net out' },
          ]} />
        </div>
      </Card>

      <GuestBackups g={g} />

      <Card title="Configuration">
        {!cfg.data ? <Spinner /> : (
          <dl className="kv">
            {Object.entries(cfg.data).filter(([k]) => k !== 'digest').sort().map(([k, v]) => (
              <Fragment key={k}><dt>{k}</dt><dd>{String(v)}</dd></Fragment>
            ))}
          </dl>
        )}
      </Card>
      {backupNow && <BackupNowModal g={g} onClose={() => setBackupNow(false)} />}
    </Drawer>
  )
}

function GuestBackups({ g }: { g: Resource }) {
  const me = useMe()
  const targets = usePoll(() => api<Target[]>('/api/targets'), 0)
  const list = usePoll(async () => {
    const out: (Backup & { targetId: string; targetName: string })[] = []
    for (const t of targets.data || []) {
      try {
        const b = await api<Backup[]>(`/api/targets/${t.id}/backups`) // every node's folder: the guest may have moved
        out.push(...b.filter((x) => x.vmid === g.vmid && x.type === g.type).map((x) => ({ ...x, targetId: t.id, targetName: t.name })))
      } catch { /* target offline */ }
    }
    return out.sort((a, b) => b.time.localeCompare(a.time))
  }, 20000, [targets.data, g.id])
  const [restore, setRestore] = useState<(Backup & { targetId: string }) | null>(null)

  return (
    <Card title="S3 backups" icon={<CloudUpload size={16} className="muted" />} flush>
      {list.loading && !list.data ? <div className="card-body"><Spinner /></div> : !list.data?.length ? (
        <div className="card-body muted">No S3 backups of this guest yet.</div>
      ) : (
        <table className="table">
          <thead><tr><th>Created</th><th>Target</th><th>Size</th><th /></tr></thead>
          <tbody>
            {list.data.slice(0, 8).map((b) => (
              <tr key={b.targetId + b.key}>
                <td>{dateTime(b.time)} {b.encrypted && <span className="badge accent" style={{ marginLeft: 6 }}>encrypted</span>}</td>
                <td className="muted">{b.targetName}</td>
                <td className="muted">{bytes(b.size)}</td>
                <td><VerifyBadge v={b.verify} compact /></td>
                <td className="actions">{me.rights.restore && <button className="btn sm" onClick={() => setRestore(b)}><RotateCcw size={13} />Restore</button>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {restore && <RestoreModal backup={restore} targetId={restore.targetId} onClose={() => setRestore(null)} />}
    </Card>
  )
}

function BackupNowModal({ g, onClose }: { g: Resource; onClose: () => void }) {
  const toast = useToast()
  const targets = usePoll(() => api<Target[]>('/api/targets'), 0)
  const [targetId, setTargetId] = useState('')
  const [mode, setMode] = useState('snapshot')
  const [options, setOptions] = useState<VzdumpOption[]>([])
  const [busy, setBusy] = useState(false)
  const tid = targetId || targets.data?.[0]?.id || ''
  return (
    <Modal title={`Back up ${g.name} to S3`} onClose={onClose} footer={
      <>
        <button className="btn" onClick={onClose}>Cancel</button>
        <button className="btn primary" disabled={!tid || busy} onClick={async () => {
          setBusy(true)
          try {
            await api('/api/backup-now', { body: { targetId: tid, vmid: g.vmid, mode, options } })
            toast('ok', `Backup of ${g.name} started. Follow it under Backup history.`)
            onClose()
          } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
        }}>{busy && <Spinner />}Start backup</button>
      </>
    }>
      {targets.data && targets.data.length === 0 ? <p className="muted">Add a backup target first, under Backups → Targets.</p> : (
        <div className="form-grid">
          <Field label="Target" full>
            <select className="select input" value={tid} onChange={(e) => setTargetId(e.target.value)}>
              {(targets.data || []).map((t) => <option key={t.id} value={t.id}>{t.name} · {targetWhere(t)}</option>)}
            </select>
          </Field>
          <Field label="Mode" full hint="Snapshot keeps the guest running. Stop gives the most consistent backup. One-off backups are zstd-compressed, unencrypted and never pruned. Use a job for encryption and retention.">
            <Segmented value={mode} onChange={setMode} options={[{ value: 'snapshot', label: 'Snapshot' }, { value: 'suspend', label: 'Suspend' }, { value: 'stop', label: 'Stop' }]} />
          </Field>
          <div className="full"><OptionsEditor value={options} onChange={setOptions} /></div>
        </div>
      )}
    </Modal>
  )
}
