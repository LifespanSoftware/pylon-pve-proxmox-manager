import { Activity, AlertTriangle, CheckCircle2, ChevronRight, CircleAlert, CloudUpload, Cpu, HardDrive, MemoryStick, Server } from 'lucide-react'
import { api, AttentionItem, Overview, pve, Resource, Task } from '../api'
import { useResources } from '../App'
import { AreaChart, ago, bytes, Callout, Card, duration, GuestIcon, Meter, pct, Ring, RunBadge, Stat, until, usePoll } from '../ui'

export default function Dashboard({ go }: { go: (to: string) => void }) {
  const { resources } = useResources()
  const nodes = resources.filter((r) => r.type === 'node')
  const guests = resources.filter((r) => (r.type === 'qemu' || r.type === 'lxc') && !r.template)
  const running = guests.filter((g) => g.status === 'running')
  const storages = dedupeStorage(resources.filter((r) => r.type === 'storage'))
  const cpu = nodes.reduce((a, n) => a + (n.cpu || 0) * (n.maxcpu || 0), 0)
  const cpuMax = nodes.reduce((a, n) => a + (n.maxcpu || 0), 0)
  const mem = nodes.reduce((a, n) => a + (n.mem || 0), 0)
  const memMax = nodes.reduce((a, n) => a + (n.maxmem || 0), 0)
  const disk = storages.reduce((a, s) => a + (s.disk || 0), 0)
  const diskMax = storages.reduce((a, s) => a + (s.maxdisk || 0), 0)

  const ov = usePoll(() => api<Overview>('/api/overview'), 6000)
  const tasks = usePoll(() => pve<Task[]>('/cluster/tasks'), 8000)
  const top = [...running].sort((a, b) => (b.cpu || 0) * (b.maxcpu || 1) - (a.cpu || 0) * (a.maxcpu || 1)).slice(0, 5)

  return (
    <div className="stack">
      <div className="page-head">
        <div>
          <h1>Overview</h1>
          <p>{nodes.length} nodes · {guests.length} guests · {running.length} running</p>
        </div>
      </div>

      <NeedsAttention go={go} />

      <div className="grid g4">
        <Stat label="CPU" icon={<Cpu size={16} />} value={<>{pct(cpu, cpuMax).toFixed(0)}<small>%</small></>} sub={`${cpu.toFixed(1)} of ${cpuMax} cores busy`} />
        <Stat label="Memory" icon={<MemoryStick size={16} />} tone="chart-2" value={<>{pct(mem, memMax).toFixed(0)}<small>%</small></>} sub={`${bytes(mem)} of ${bytes(memMax)}`} />
        <Stat label="Storage" icon={<HardDrive size={16} />} tone="warn" value={<>{pct(disk, diskMax).toFixed(0)}<small>%</small></>} sub={`${bytes(disk)} of ${bytes(diskMax)}`} />
        <BackupStat ov={ov.data} />
      </div>

      {ov.data && ov.data.targets === 0 && (
        <Callout tone="info">
          No off-site backups yet. <a href="#/backups/targets">Add a backup target</a> (S3, a folder or an SMB share) and a job to start protecting your guests.
        </Callout>
      )}

      <div className="grid g3">
        {nodes.map((n) => <NodeCard key={n.id} node={n} guests={guests.filter((g) => g.node === n.node)} />)}
      </div>

      <div className="grid g3">
        <Card title="Backup jobs" icon={<CloudUpload size={16} className="muted" />} actions={<button className="btn sm" onClick={() => go('backups')}>Manage</button>} flush>
          {!ov.data?.jobs.length ? (
            <div className="card-body muted">No backup jobs yet.</div>
          ) : (
            <table className="table">
              <tbody>
                {ov.data.jobs.map((j) => (
                  <tr key={j.id} className="clickable" onClick={() => go('backups')}>
                    <td>
                      <div style={{ fontWeight: 600 }}>{j.name}</div>
                      <div className="small muted">{j.enabled ? (j.next ? `Next ${until(j.next)}` : 'Manual only') : 'Disabled'}</div>
                    </td>
                    <td className="right">{j.lastRun ? <><RunBadge status={j.lastRun.status} /><div className="small muted">{ago(j.lastRun.started)}</div></> : <span className="muted small">Never run</span>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </Card>

        <Card title="Busiest guests" icon={<Activity size={16} className="muted" />} actions={<button className="btn sm" onClick={() => go('guests')}>All guests</button>} flush>
          <table className="table">
            <tbody>
              {top.map((g) => (
                <tr key={g.id} className="clickable" onClick={() => go(`guests/${g.vmid}`)}>
                  <td><div className="guest-name"><GuestIcon type={g.type} /><div>{g.name}<div className="small muted" style={{ fontWeight: 400 }}>{g.vmid} · {g.node}</div></div></div></td>
                  <td style={{ width: 120 }}><Meter value={(g.cpu || 0) * 100} detail={`${((g.cpu || 0) * 100).toFixed(0)}%`} /></td>
                </tr>
              ))}
            </tbody>
          </table>
        </Card>

        <Card title="Recent tasks" icon={<Server size={16} className="muted" />} actions={<button className="btn sm" onClick={() => go('tasks')}>All tasks</button>} flush>
          <table className="table">
            <tbody>
              {(tasks.data || []).slice(0, 6).map((t) => (
                <tr key={t.upid} className="clickable" onClick={() => go('tasks')}>
                  <td className="cell-shrink">
                    <div className="ellipsis" style={{ fontWeight: 600 }}>{taskLabel(t)}</div>
                    <div className="small muted ellipsis">{t.node} · {t.user} · {ago(t.starttime)}</div>
                    <TaskError t={t} />
                  </td>
                  <td className="right nowrap"><TaskStatus t={t} /></td>
                </tr>
              ))}
            </tbody>
          </table>
        </Card>
      </div>
    </div>
  )
}

function BackupStat({ ov }: { ov?: Overview }) {
  if (!ov) return <Stat label="Backups (7 days)" icon={<CloudUpload size={16} />} value="–" />
  const { ok, failed, bytes: b } = ov.week
  return (
    <Stat
      label="Backups (7 days)"
      icon={failed ? <AlertTriangle size={16} /> : <CheckCircle2 size={16} />}
      tone={failed ? 'err' : 'ok'}
      value={<>{ok}<small>ok</small>{failed > 0 && <span style={{ color: 'var(--err)', marginLeft: 10 }}>{failed}<small style={{ color: 'var(--err)' }}>failed</small></span>}</>}
      sub={`${bytes(b)} sent to S3`}
    />
  )
}

function NodeCard({ node, guests }: { node: Resource; guests: Resource[] }) {
  const rrd = usePoll(() => pve<any[]>(`/nodes/${node.node}/rrddata?timeframe=hour&cf=AVERAGE`), 30000, [node.node])
  const pts = (rrd.data || []).filter((p) => p.cpu !== undefined)
  return (
    <Card className="node-card" title={<span className="row"><span className={`dot ${node.status === 'online' ? 'ok' : 'err'}`} />{node.node}</span>} actions={<span className="small muted">up {duration(node.uptime)}</span>}>
      <div className="stack" style={{ gap: 14 }}>
        <div className="row" style={{ justifyContent: 'space-between' }}>
          <Ring value={(node.cpu || 0) * 100} label="CPU" sub={`${node.maxcpu} cores`} />
          <Ring value={pct(node.mem, node.maxmem)} label="Memory" sub={`${bytes(node.mem, 0)} / ${bytes(node.maxmem, 0)}`} />
        </div>
        <AreaChart
          height={70}
          max={1}
          series={[
            { values: pts.map((p) => p.cpu), color: 'var(--chart-1)', label: 'CPU' },
            { values: pts.map((p) => (p.memused || 0) / (p.memtotal || 1)), color: 'var(--chart-2)', label: 'Memory' },
          ]}
        />
        <div className="small muted">{guests.filter((g) => g.status === 'running').length} of {guests.length} guests running</div>
      </div>
    </Card>
  )
}

/** Short status badge. PVE puts the whole error message in `status`, so the
 *  badge says Failed/Warnings and TaskError shows the message, truncated. */
export function TaskStatus({ t }: { t: Task }) {
  if (!t.endtime) return <span className="badge info"><span className="dot pulse" style={{ background: 'var(--info)' }} />Running</span>
  if (!t.status || t.status === 'OK') return <span className="badge ok"><span className="dot ok" />OK</span>
  if (t.status.startsWith('WARNINGS')) return <span className="badge warn" title={t.status}><span className="dot warn" />Warnings</span>
  return <span className="badge err" title={t.status}><span className="dot err" />Failed</span>
}

export function TaskError({ t }: { t: Task }) {
  if (!t.endtime || !t.status || t.status === 'OK') return null
  return <div className="small ellipsis" style={{ color: t.status.startsWith('WARNINGS') ? 'var(--warn)' : 'var(--err)' }} title={t.status}>{t.status}</div>
}

export function taskLabel(t: Task): string {
  const names: Record<string, string> = {
    vncshell: 'Node shell', termproxy: 'Node shell', spiceproxy: 'SPICE console', qmstart: 'Start VM', qmstop: 'Stop VM', qmshutdown: 'Shutdown VM', qmreboot: 'Reboot VM', vncproxy: 'Console', vzdump: 'Backup',
    vzstart: 'Start CT', vzstop: 'Stop CT', vzshutdown: 'Shutdown CT', vzreboot: 'Reboot CT', aptupdate: 'Update package database',
    qmrestore: 'Restore VM', vzrestore: 'Restore CT', qmigrate: 'Migrate VM', vzmigrate: 'Migrate CT', qmclone: 'Clone VM', qmsnapshot: 'Snapshot',
  }
  return `${names[t.type] || t.type}${t.id ? ' ' + t.id : ''}`
}

function dedupeStorage(list: Resource[]): Resource[] {
  const seen = new Set<string>()
  return list.filter((s) => {
    const k = s.shared ? s.storage! : s.id
    if (seen.has(k)) return false
    seen.add(k)
    return true
  })
}

/** What needs someone to act, first on the page; a quiet line when nothing does. */
function NeedsAttention({ go }: { go: (to: string) => void }) {
  const list = usePoll(() => api<AttentionItem[]>('/api/attention'), 30000)
  if (!list.data) return null
  if (list.data.length === 0) {
    return <div className="row small" style={{ color: 'var(--ok)', marginTop: -6 }}><CheckCircle2 size={15} />Nothing needs attention</div>
  }
  const errs = list.data.filter((i) => i.level === 'err').length
  return (
    <Card flush title={<span className="row" style={{ gap: 8 }}>Needs attention <span className={`badge ${errs ? 'err' : 'warn'}`}>{list.data.length}</span></span>}
      icon={<AlertTriangle size={16} color={errs ? 'var(--err)' : 'var(--warn)'} />}>
      <div className="attention">
        {list.data.map((it) => (
          <button key={it.id} className="attention-item" onClick={() => it.link && go(it.link)} disabled={!it.link}>
            {it.level === 'err' ? <CircleAlert size={16} color="var(--err)" /> : <AlertTriangle size={16} color="var(--warn)" />}
            <div style={{ flex: 1, minWidth: 0 }}>
              <div style={{ fontWeight: 600 }}>{it.title}</div>
              {it.detail && <div className="small muted" style={{ overflowWrap: 'anywhere' }}>{it.detail}</div>}
            </div>
            {it.link && <ChevronRight size={15} className="muted" />}
          </button>
        ))}
      </div>
    </Card>
  )
}
