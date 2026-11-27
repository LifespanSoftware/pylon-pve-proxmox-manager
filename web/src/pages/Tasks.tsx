import { useState } from 'react'
import { Activity } from 'lucide-react'
import { pve, Task } from '../api'
import { taskLabel } from './Dashboard'
import { Card, dateTime, duration, Empty, Modal, Spinner, StatusBadge, usePoll } from '../ui'

export default function Tasks() {
  const tasks = usePoll(() => pve<Task[]>('/cluster/tasks'), 5000)
  const [open, setOpen] = useState<Task | null>(null)
  return (
    <div className="stack">
      <div className="page-head"><div><h1>Tasks</h1><p>Recent cluster tasks from Proxmox VE</p></div></div>
      <Card flush>
        {!tasks.data ? <div className="card-body"><Spinner /></div> : !tasks.data.length ? <Empty icon={<Activity size={20} />} title="No recent tasks" /> : (
          <table className="table">
            <thead><tr><th>Task</th><th>Node</th><th>User</th><th>Started</th><th>Duration</th><th>Status</th></tr></thead>
            <tbody>
              {tasks.data.map((t) => (
                <tr key={t.upid} className="clickable" onClick={() => setOpen(t)}>
                  <td><b>{taskLabel(t)}</b></td>
                  <td className="muted">{t.node}</td>
                  <td className="muted">{t.user}</td>
                  <td className="muted nowrap">{dateTime(t.starttime)}</td>
                  <td className="muted">{t.endtime ? duration(t.endtime - t.starttime || 1) : duration(Date.now() / 1000 - t.starttime)}</td>
                  <td>{t.endtime ? <StatusBadge status={t.status === 'OK' ? 'ok' : t.status || 'error'} label={t.status} /> : <span className="badge info">running</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </Card>
      {open && <TaskLog t={open} onClose={() => setOpen(null)} />}
    </div>
  )
}

function TaskLog({ t, onClose }: { t: Task; onClose: () => void }) {
  const log = usePoll(() => pve<{ n: number; t: string }[]>(`/nodes/${t.node}/tasks/${encodeURIComponent(t.upid)}/log?limit=1000`), t.endtime ? 0 : 2000)
  return (
    <Modal wide title={taskLabel(t)} onClose={onClose}>
      <div className="small muted mono">{t.upid}</div>
      <div className="log">{(log.data || []).map((l) => <div key={l.n}>{l.t}</div>)}</div>
    </Modal>
  )
}
