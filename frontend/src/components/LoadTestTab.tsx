import { useCallback, useEffect, useRef, useState } from 'react';
import { CircleAlert, Download, Play, Square, Zap } from 'lucide-react';
import { download, fmtCompact, fmtElapsed, stamp } from '../api';
import { PROVIDERS, providerConfig, providerName } from '../providers';
import { applyTagMode } from '../tags';
import { CheckboxField, EmptyState, HeaderActions, Ledger, SelectField, useConfirm, useToast, type LedgerTone } from '../ui';
import type { LoadRow, LoadSnapshot, Percentiles, PhaseSnapshot, ProviderId, Settings, TestCase } from '../types';

const ALL = '__all';

const PHASE_TONE: Record<PhaseSnapshot['status'], LedgerTone> = {
  waiting: 'dorm', running: 'run', finishing: 'run', done: 'ok', stopped: 'warn', skipped: 'dorm',
};

/** p50, p90 and p99 as one stacked bar. `scale` is the number of ms a full bar stands for. */
function Latency({ label, p, scale }: { label: string; p: Percentiles; scale: number }) {
  const { p50, p90, p99 } = p ?? {};
  const known = p50 != null && p90 != null && p99 != null;
  const width = (ms: number) => ({ width: `${(100 * Math.max(0, ms)) / scale}%` });
  return (
    <div className="latency" title={p?.max != null ? `Slowest: ${p.max} ms` : undefined}>
      <span className="overline">{label}</span>
      <span className="latency-bar">
        {known && <><span className="lat-50" style={width(p50)} /><span className="lat-90" style={width(p90 - p50)} /><span className="lat-99" style={width(p99 - p90)} /></>}
      </span>
      <span className="mono latency-text">{known ? `${p50} / ${p90} / ${p99.toLocaleString('en-US')}` : '—'}</span>
    </div>
  );
}

function PhaseCard({ ph, scale }: { ph: PhaseSnapshot; scale: number }) {
  const live = ph.status === 'running' || ph.status === 'finishing';
  const kpis = [
    { label: 'OK', value: String(ph.ok) },
    { label: 'Failed', value: String(ph.failed), tone: ph.failed ? 'c-err' : 'muted' },
    live
      ? { label: 'In flight', value: String(ph.inflight), title: `Peak: ${ph.maxInflight}` }
      : { label: 'Peak in flight', value: String(ph.maxInflight) },
    {
      label: 'Done / s', value: ph.throughput == null ? '—' : String(ph.throughput),
      title: ph.sendRate == null ? undefined : `Send rate: ${ph.sendRate}/s`,
    },
  ];
  return (
    <section className="card phase">
      <div className="phase-head">
        <span className="card-title">{ph.name}</span>
        <span className="mono muted">{ph.total} @ {ph.rps} req/s</span>
        <span className="grow" />
        <Ledger tone={PHASE_TONE[ph.status]} className="ledger-strong">{ph.status}</Ledger>
      </div>
      <div className="phase-progress">
        <div title={`Sent: ${ph.sent}`}>
          <span>Done <b>{ph.done}</b> of {ph.total}</span>
          <span className="mono muted">{fmtElapsed(ph.elapsedS || 0)}</span>
        </div>
        <span className={`meter ${ph.status === 'done' ? 'meter-ok' : ''}`}><span style={{ width: `${(100 * ph.done) / Math.max(1, ph.total)}%` }} /></span>
      </div>
      <div className="kpis">
        {kpis.map(k => (
          <div key={k.label} title={k.title}><span className="overline">{k.label}</span><span className={`kpi ${k.tone ?? ''}`}>{k.value}</span></div>
        ))}
      </div>
      <div className="latencies">
        <Latency label="TTFB" p={ph.ttfbMs} scale={scale} />
        <Latency label="Total" p={ph.latencyMs} scale={scale} />
        <div className="latency-legend">
          <span><i className="lat-50" />p50</span><span><i className="lat-90" />p90</span><span><i className="lat-99" />p99 · ms</span>
        </div>
      </div>
      {ph.errors?.length > 0 && (
        <div className="phase-errors">
          {ph.errors.map(([msg, n]) => <div key={msg}><CircleAlert size={14} /><b>{n} ×</b><span>{msg}</span></div>)}
        </div>
      )}
    </section>
  );
}

export function LoadTestTab({ active, settings, setSettings, cases, snap, setSnap }: {
  active: boolean;
  settings: Settings;
  setSettings: (fn: (s: Settings) => Settings) => void;
  cases: TestCase[];
  snap: LoadSnapshot | null; // kept in the app shell, which also shows it in the sidebar
  setSnap: (s: LoadSnapshot) => void;
}) {
  const toast = useToast();
  const confirm = useConfirm();
  const [category, setCategory] = useState(ALL);
  const [lost, setLost] = useState(false);
  const timer = useRef<number | undefined>(undefined);

  const updateRow = (id: ProviderId, patch: Partial<LoadRow>) =>
    setSettings(s => ({ ...s, load: { ...s.load, [id]: { ...s.load[id], ...patch } } }));

  const poll = useCallback(async () => {
    window.clearTimeout(timer.current);
    try {
      const data: LoadSnapshot = await (await fetch('/api/loadtest/status')).json();
      setSnap(data);
      setLost(false);
      if (data.running) timer.current = window.setTimeout(poll, 500);
    } catch {
      setLost(true);
    }
  }, [setSnap]);

  useEffect(() => { poll(); return () => window.clearTimeout(timer.current); }, [poll]); // resumes a running test after reload

  async function start() {
    const chosen = cases.filter(c => category === ALL || c.category === category);
    const phases = PROVIDERS.filter(p => settings.load[p.id].on).map(p => {
      const ps = settings.providers[p.id];
      return {
        provider: p.id,
        config: providerConfig(p.id, ps),
        texts: [...new Set(chosen.map(c => applyTagMode(c.text, ps.tagMode)).filter(Boolean))],
        rps: Number(settings.load[p.id].rps),
        total: Math.round(Number(settings.load[p.id].total)),
      };
    });
    if (!phases.length) return toast('Tick at least one provider for the load test.');
    const ok = await confirm({
      title: 'Start the load test?',
      plan: phases.map(ph => ({ name: providerName(ph.provider), detail: `${ph.total} @ ${ph.rps} req/s` })),
      totals: [{ label: 'Different sentences', value: String(chosen.length) }],
      description: <span>Providers run one after another, each cycling through the same sentences.</span>,
      warning: phases.some(ph => ph.provider === 'deepgram') ? 'Deepgram requests are billed to your Deepgram account.' : undefined,
      confirmLabel: 'Start load test',
      confirmIcon: Play,
    });
    if (!ok) return;
    try {
      const res = await fetch('/api/loadtest/start', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ phases }) });
      const data = await res.json();
      if (!res.ok) return toast(data.error || `HTTP ${res.status}`, 'error');
      setSnap(data);
      setLost(false);
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(poll, 500);
    } catch (e) {
      toast(`Server not reachable (${(e as Error).message})`, 'error');
    }
  }

  async function stop() {
    const data = await fetch('/api/loadtest/stop', { method: 'POST' }).then(r => r.json()).catch(() => null);
    if (data) setSnap(data);
    else toast('Could not reach the server to stop the load test.', 'error');
  }

  const phases = snap?.phases ?? [];
  const current = phases.findIndex(p => p.status === 'running' || p.status === 'finishing') + 1;
  // One scale for every bar, so providers can be compared by eye.
  const scale = Math.max(1, ...phases.flatMap(p => [p.ttfbMs?.p99 ?? 0, p.latencyMs?.p99 ?? 0])) / 0.98;

  return (
    <>
      <HeaderActions show={active}>
        <button type="button" id="f-lt-export" className="btn" disabled={!phases.length}
          onClick={() => download(`tts-loadtest-${stamp()}.json`, JSON.stringify(snap, null, 2), 'application/json')}>
          <Download size={14} />Export JSON
        </button>
      </HeaderActions>

      <section className="card">
        <div className="scroll-x">
          <div className="lt-table">
            <div className="table-head lt-row">
              <span>Order</span><span>Provider</span><span>Requests / s</span><span>Total requests</span><span>Time to send</span>
            </div>
            {PROVIDERS.map((p, i) => {
              const row = settings.load[p.id];
              const rps = Number(row.rps), total = Number(row.total);
              return (
                <div className="lt-row lt-plan" key={p.id}>
                  <span className="mono lt-order">{i + 1}</span>
                  <span id={`f-lt-${p.id}-on`}>
                    <CheckboxField className="check-strong" checked={row.on} onCheckedChange={v => updateRow(p.id, { on: v })}>{p.name}</CheckboxField>
                  </span>
                  <span><input id={`f-lt-${p.id}-rps`} className="input input-num" type="number" aria-label={`${p.name} requests per second`}
                    min={0.1} step="any" value={row.rps} onChange={e => updateRow(p.id, { rps: e.target.value })} /></span>
                  <span><input id={`f-lt-${p.id}-total`} className="input input-num" type="number" aria-label={`${p.name} total requests`}
                    min={1} step={1} value={row.total} onChange={e => updateRow(p.id, { total: e.target.value })} /></span>
                  <span className="lt-time">{rps > 0 && total > 0 ? `about ${fmtCompact(Math.max(0, total - 1) / rps)}` : '—'}</span>
                </div>
              );
            })}
          </div>
        </div>
        <div className="lt-foot">
          <div id="f-lt-category">
            <SelectField className="select-sm select-sentences" value={category} onValueChange={setCategory} ariaLabel="Sentences"
              options={[{ value: ALL, label: 'Sentences: all test cases' }, ...[...new Set(cases.map(c => c.category))].map(c => ({ value: c, label: `Sentences: ${c}` }))]} />
          </div>
          <span className="foot-hint">Providers run one after another. Rate ≥ total sends everything at once.</span>
          <span className="grow" />
          <span role="status">
            {lost ? <Ledger tone="err" title="Is the Go server still running?">Server not responding</Ledger>
              : snap?.running ? (
                <Ledger tone="run" title={snap.stopping ? 'Waiting for requests already in flight' : undefined}>
                  {snap.stopping ? 'Stopping' : current ? `Running · phase ${current} of ${phases.length}` : 'Running'}
                </Ledger>
              ) : snap?.finishedAt ? (
                <Ledger tone="ok" title={snap.report ? `Report saved to outputs/${snap.report}` : undefined}>Finished {snap.finishedAt.slice(11)}</Ledger>
              ) : null}
          </span>
          {snap?.running
            ? <button type="button" className="btn btn-md btn-stop" disabled={snap.stopping} onClick={stop}><Square size={12} />Stop</button>
            : <button type="button" id="f-lt-start" className="btn btn-md btn-primary" onClick={start}><Play size={14} />Start load test</button>}
        </div>
      </section>

      {phases.length > 0 ? (
        <div className="cards-grid">{phases.map(ph => <PhaseCard key={ph.provider} ph={ph} scale={scale} />)}</div>
      ) : (
        <EmptyState icon={Zap} title="No load test run yet">
          Set a rate and count per provider, then start. Throughput and latency show here live.
        </EmptyState>
      )}
    </>
  );
}
