import { useState } from 'react'
import { CANCELLABLE_STATES, cancelAndRerunWorkflow, cancelWorkflow, logURL, type WorkflowStatus } from '../api/client'
import { Badge } from './Badge'
import { LiveDuration } from './LiveDuration'
import { fmtTime } from '../format'

function CancelButton({ wf }: { wf: WorkflowStatus }) {
  const [busyAction, setBusyAction] = useState<'cancel' | 'rerun' | null>(null)
  const [err, setErr] = useState<string | null>(null)

  if (!CANCELLABLE_STATES.includes(wf.state)) {
    return <span className="muted">—</span>
  }

  const runAction = async (action: 'cancel' | 'rerun') => {
    const prompt = action === 'cancel'
      ? `Cancel workflow "${wf.name}"? This cancels the GitHub run and deletes its VM.`
      : `Cancel and rerun workflow "${wf.name}"? This cancels the whole GitHub run, deletes its VM, and reruns only this job (and jobs that depend on it); the run's other jobs stay canceled.`
    if (!window.confirm(prompt)) {
      return
    }
    setBusyAction(action)
    setErr(null)
    try {
      if (action === 'cancel') {
        await cancelWorkflow(wf.name)
      } else {
        await cancelAndRerunWorkflow(wf.name)
      }
      // The row updates via the SSE-driven refresh once the state changes.
    } catch (e) {
      setErr(String(e instanceof Error ? e.message : e))
    } finally {
      setBusyAction(null)
    }
  }

  return (
    <>
      <div style={{ display: 'flex', gap: 4, flexWrap: 'wrap' }}>
        <button className="btn-danger sm" onClick={() => runAction('cancel')} disabled={busyAction !== null}>
          {busyAction === 'cancel' ? 'Canceling…' : 'Cancel'}
        </button>
        <button className="btn-danger sm" onClick={() => runAction('rerun')} disabled={busyAction !== null}>
          {busyAction === 'rerun' ? 'Rerunning…' : 'Cancel + Rerun'}
        </button>
      </div>
      {err && <div className="err-text">{err}</div>}
    </>
  )
}

function LogLinks({ wf }: { wf: WorkflowStatus }) {
  const logs = wf.logs ?? []
  if (logs.length === 0) return <span className="muted">—</span>
  const jobUrl = wf.job_url || (wf.repo_full_name && wf.run_id && wf.job_id
    ? `https://github.com/${wf.repo_full_name}/actions/runs/${wf.run_id}/job/${wf.job_id}`
    : null)
  return (
    <div className="log-links">
      {logs.map((l) => {
        const canView = l.id === 'job' || (l.content_type?.startsWith('text/') ?? false)
        return (
          <div key={l.id} className="log-item">
            <span className="mono">{l.id}:</span>{' '}
            {canView ? (
              <>
                <a
                  className="loglink"
                  href={logURL(wf.name, l.id, true, jobUrl)}
                  target="_blank"
                  rel="noopener noreferrer"
                  title={`View ${l.filename ?? l.id}`}
                >
                  view
                </a>
                <span className="muted">·</span>{' '}
                <a
                  className="loglink"
                  href={logURL(wf.name, l.id)}
                  download
                  title={`Download ${l.filename ?? l.id}`}
                >
                  download
                </a>
              </>
            ) : (
              <a
                className="loglink"
                href={logURL(wf.name, l.id)}
                download
                title={`Download ${l.filename ?? l.id}`}
              >
                download
              </a>
            )}
          </div>
        )
      })}
    </div>
  )
}

function WorkflowRow({ wf }: { wf: WorkflowStatus }) {
  const jobUrl = wf.job_url || (wf.repo_full_name && wf.run_id && wf.job_id
    ? `https://github.com/${wf.repo_full_name}/actions/runs/${wf.run_id}/job/${wf.job_id}`
    : null)

  return (
    <tr>
      <td>
        <Badge value={wf.state} />
        {wf.state === 'vm_completed' && <div className="hint">awaiting GitHub</div>}
      </td>
      <td>
        <div className="mono">{wf.name}</div>
        {wf.error && <div className="err-text">{wf.error}</div>}
        {wf.result && <div className="muted">{wf.result}</div>}
      </td>
      <td>
        {wf.repo_url ? (
          <a href={wf.repo_url} target="_blank" rel="noreferrer">{wf.repo_full_name ?? wf.repo_url}</a>
        ) : (
          wf.repo_full_name ?? '—'
        )}
        <div className="muted">
          {jobUrl ? (
            <a
              className="loglink"
              href={jobUrl}
              target="_blank"
              rel="noopener noreferrer"
              title={`Open job run on GitHub: ${jobUrl}`}
            >
              {wf.workflow_name ?? 'workflow'}{wf.job_name ? ` / ${wf.job_name}` : ''} ↗
            </a>
          ) : (
            `${wf.workflow_name ?? ''}${wf.job_name ? ` / ${wf.job_name}` : ''}`
          )}
        </div>
      </td>
      <td>
        {(wf.labels ?? []).map((l) => <span key={l} className="chip sm">{l}</span>)}
      </td>
      <td className="mono">{wf.pool ?? '—'}</td>
      <td className="mono">{wf.vm_id ?? '—'}</td>
      <td>{fmtTime(wf.queued_at)}</td>
      <td><LiveDuration from={wf.started_at} to={wf.completed_at} /></td>
      <td><LogLinks wf={wf} /></td>
      <td>
        <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
          <CancelButton wf={wf} />
          {jobUrl && (
            <a
              className="loglink"
              href={jobUrl}
              target="_blank"
              rel="noreferrer"
              title={`Open run on GitHub: ${jobUrl}`}
              style={{ fontSize: 11 }}
            >
              GitHub run ↗
            </a>
          )}
        </div>
      </td>
    </tr>
  )
}

export function WorkflowsView({ workflows }: { workflows: WorkflowStatus[] }) {
  return (
    <section>
      <h2>Workflows <span className="muted">({workflows.length})</span></h2>
      {workflows.length === 0 ? (
        <p className="muted">No running or recently-completed workflows.</p>
      ) : (
        <table className="tbl">
          <thead>
            <tr>
              <th>State</th><th>Runner</th><th>Repository</th><th>Labels</th>
              <th>Pool</th><th>VM</th><th>Queued</th><th>Duration</th><th>Logs</th><th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {workflows.map((wf) => <WorkflowRow key={wf.name} wf={wf} />)}
          </tbody>
        </table>
      )}
    </section>
  )
}
