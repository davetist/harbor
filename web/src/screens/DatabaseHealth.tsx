import { useEffect, useRef, useState } from 'react'
import { operationNames } from '../components'
import type { Operation, Ship } from '../model'

export function needsAttention(ship: Ship) {
  const db = ship.health?.database
  return Boolean(ship.health?.missed?.length || db?.nearLimit || db?.rapid || db?.bloated || db?.stale)
}

function size(n: number) {
  return n >= 2 ** 30 ? `${(n / 2 ** 30).toFixed(1)} GiB` : `${(n / 2 ** 20).toFixed(1)} MiB`
}

function ConfirmCompact({ ship, confirm, cancel, disabled }: { ship: Ship; confirm: () => void; cancel: () => void; disabled: boolean }) {
  const dialog = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const view = dialog.current!
    view.showModal()
    view.querySelector('button')?.focus()
    return () => view.close()
  }, [])
  return <dialog ref={dialog} className="removal-confirmation" aria-labelledby="compact-title" aria-describedby="compact-description" onCancel={cancel}>
    <h2 id="compact-title">Compact the event database?</h2>
    <div id="compact-description">
      <p>Harbor will keep {ship.nickname || ship.name} stopped while it copies the latest event log, compares every record and verifies a recovery export.</p>
      <p>Only the verified copy can replace the original. All events are retained. Allow extra disk space for temporary files and the export.</p>
      <p>Start the ship manually when the job finishes.</p>
    </div>
    <footer><button onClick={cancel}>Cancel</button><button disabled={disabled} onClick={confirm}>Compact database</button></footer>
  </dialog>
}

export function DatabaseHealth({ ship, run, busy, review }: { ship: Ship; run: (op: Operation) => void; busy: boolean; review?: () => void }) {
  const [confirming, setConfirming] = useState(false)
  const health = ship.health
  if (!health) return null
  const db = health.database
  const warning = needsAttention(ship)
  if (review && !warning) return null
  const stopped = ship.state === 'stopped' && !ship.desiredRunning
  const disabled = busy || !stopped || ship.recoveryBlocked || !health.tools || !db?.unused
  return <section className={`database-health${warning ? ' has-warning' : ''}`} aria-label="Database health">
    <div className="health-heading">
      <h2>{warning ? 'Maintenance needs attention' : 'Event database'}</h2>
      {review && <button className="text-button" onClick={review}>Review maintenance →</button>}
    </div>
    {warning && <ul aria-live="polite">
      {health.missed?.map(item => <li key={item.kind}><strong>{operationNames[item.kind]} skipped {item.count} times.</strong> {item.reason}</li>)}
      {db && db.stale > 0 && <li><strong>{db.stale} stale {db.stale === 1 ? 'reader' : 'readers'} detected.</strong> Check for interrupted backups. A clean stop and restart can release old readers.</li>}
      {db?.rapid && <li>The database grew by at least 1 GiB within an hour. Check long-running backups.</li>}
      {db?.nearLimit && <li>At least 80% of the recorded database limit is in use. Check free disk space before restarting.</li>}
      {db?.bloated && <li>About {size(db.unused)} may be reclaimable with offline compaction.</li>}
    </ul>}
    {!review && <>
      {db ? <div className="database-size">
        <p>Latest event log <strong>{size(db.bytes)}</strong> of {size(db.mapBytes)} mapped</p>
        <meter aria-label="Database map usage" min={0} max={db.mapBytes} value={db.bytes}/>
        <p>Estimated unused space <strong>{size(db.unused)}</strong> · {ship.state !== 'running' ? 'Reader check requires a running ship' : !db.readersChecked ? 'Reader check unavailable' : db.stale ? 'Stale readers detected' : 'No stale readers detected'}</p>
      </div> : <p>Database measurements unavailable. Harbor checks supported event logs every minute.</p>}
      <div className="health-action">
        <p>{!health.tools ? 'Install the LMDB tools mdb_copy and mdb_dump on the Harbor host to enable compaction.' : !stopped ? 'Stop the ship from Overview before compacting.' : !db?.unused ? 'No reclaimable space confirmed.' : 'Creates a verified recovery export and leaves the ship stopped.'}</p>
        <button disabled={disabled} onClick={() => setConfirming(true)}>Compact database…</button>
      </div>
      {confirming && <ConfirmCompact ship={ship} disabled={disabled} cancel={() => setConfirming(false)} confirm={() => { setConfirming(false); run('compact') }}/>}
    </>}
  </section>
}
