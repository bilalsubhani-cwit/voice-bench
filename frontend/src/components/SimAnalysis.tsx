import { useEffect, useRef, useState, type KeyboardEvent, type PointerEvent, type ReactNode } from 'react';
import { ToggleGroup } from 'radix-ui';
import { CircleCheck, CircleX, Info, TriangleAlert, type LucideIcon } from 'lucide-react';
import { fmtDuration } from '../api';
import { Ledger, type LedgerTone } from '../ui';
import type { AnalysisLevel, Percentiles, PhaseAnalysis, SimCount, StepAnalysis, TimeSlice } from '../types';

// The rules and the sentences come from the server (backend/analysis.go and analysistext.go), so the
// saved report says the same as this page.

const LEVELS: Record<AnalysisLevel, { icon: LucideIcon; tone: LedgerTone; label: string }> = {
  good: { icon: CircleCheck, tone: 'ok', label: 'Good' },
  info: { icon: Info, tone: 'dorm', label: 'Note' },
  warn: { icon: TriangleAlert, tone: 'warn', label: 'Needs a look' },
  bad: { icon: CircleX, tone: 'err', label: 'Problem' },
};

const CAUSES: Record<string, string> = {
  server: 'TTS server', connection: 'Network or server gateway', pc: 'This PC', limit: 'API key limits',
  unclear: 'Not clear', mixed: 'No single cause',
};

const CHANGES: Record<string, string> = {
  better: 'Better', worse: 'Worse', mixed: 'Mixed', same: 'About the same', unsure: 'Too few lines',
};

const callsText = (n: number) => `${n} ${n === 1 ? 'call' : 'calls'}`;
const num = (n?: number) => (n == null ? '—' : n.toLocaleString('en-US'));
const pctOf = (n: number, of: number) => (of ? `${((100 * n) / of).toFixed(1).replace(/\.0$/, '')}%` : '—');
const times = (p: Percentiles) => [num(p.p50), num(p.p90), num(p.p99), num(p.max)];
const utcClock = (iso: string) => iso.slice(11, 19);
const sliceClock = (step: StepAnalysis, s: TimeSlice) => new Date(Date.parse(step.from) + s.at * 1000).toISOString().slice(11, 19);

/* ------------------------------------------------------------------ plain summary */

export function SimAnalysis({ analysis, limitMs }: { analysis: PhaseAnalysis; limitMs: number }) {
  const level = LEVELS[analysis.level];
  const { steps, compared } = analysis;
  // Open on the step that says most: the first with many bad lines, or else the biggest.
  const telling = steps.find(s => s.status === 'failed' || s.spells.length > 0) ?? steps[steps.length - 1];
  const [picked, setPicked] = useState<string | null>(null);
  const step = steps.find(s => String(s.calls) === picked) ?? telling;

  return (
    <div className="analysis" id="sim-analysis">
      <div className="analysis-head">
        <span className="overline">What this means</span>
        <Ledger tone={level.tone}>{level.label}</Ledger>
      </div>
      <div className="analysis-headline">{analysis.headline}</div>
      <ul className="findings">
        {analysis.summary.map((f, i) => {
          const { icon: Icon, tone, label } = LEVELS[f.level];
          return (
            <li key={i} className={`tone-${tone}`}>
              <Icon size={15} aria-label={label} /><span>{f.text}</span>
            </li>
          );
        })}
      </ul>
      {analysis.nextSteps.length > 0 && (
        <div className="next-steps">
          <span className="overline">What to do next</span>
          <ol>
            {analysis.nextSteps.map((n, i) => (
              <li key={i}><b>{n.who === 'admin' ? 'Engine or server admin' : 'You'}</b><span>{n.text}</span></li>
            ))}
          </ol>
        </div>
      )}
      {step && (
        <details className="engine">
          <summary>Engine details</summary>
          <div className="engine-body">
            {steps.length > 1 && (
              <ToggleGroup.Root type="single" className="voice-picker" aria-label="Step to show"
                value={String(step.calls)} onValueChange={v => { if (v) setPicked(v); }}>
                {steps.map(s => <ToggleGroup.Item key={s.calls} value={String(s.calls)} className="chip">{callsText(s.calls)}</ToggleGroup.Item>)}
              </ToggleGroup.Root>
            )}
            <StepDetails key={step.calls} step={step} limitMs={limitMs} />
            {compared && (
              <Block title={`Compared with ${compared.startedAt.replace('T', ' ')}`} hint={compared.note || `Same settings. Report: outputs/${compared.report}`}>
                <Table heads={['Calls', 'Good before', 'Good now', 'Wait p50 before', 'p50 now', 'p99 before', 'p99 now', 'Result']}
                  rows={compared.steps.map(c => [c.calls, `${c.goodWas}%`, `${c.goodNow}%`, num(c.p50Was), num(c.p50Now), num(c.p99Was), num(c.p99Now), CHANGES[c.change]])} />
              </Block>
            )}
          </div>
        </details>
      )}
    </div>
  );
}

/* ------------------------------------------------------------------ engine details */

function Block({ title, hint, children }: { title: string; hint?: ReactNode; children: ReactNode }) {
  return (
    <div className="engine-block">
      <div className="engine-title">{title}</div>
      {hint && <div className="foot-hint">{hint}</div>}
      {children}
    </div>
  );
}

function Table({ heads, rows }: { heads: string[]; rows: ReactNode[][] }) {
  return (
    <div className="scroll-x">
      <table className="engine-table">
        <thead><tr>{heads.map(h => <th key={h}>{h}</th>)}</tr></thead>
        <tbody>{rows.map((cells, i) => <tr key={i}>{cells.map((c, j) => <td key={j}>{c}</td>)}</tr>)}</tbody>
      </table>
    </div>
  );
}

const causeRows = (causes: SimCount[]) => {
  const total = causes.reduce((n, c) => n + c.n, 0);
  return causes.map(c => [CAUSES[c.name] ?? c.name, num(c.n), pctOf(c.n, total)]);
};

function StepDetails({ step, limitMs }: { step: StepAnalysis; limitMs: number }) {
  const end = new Date(Date.parse(step.from) + step.measuredS * 1000).toISOString();
  const hasServer = step.serverMs.p50 != null;
  const waits: [string, Percentiles][] = [
    ['Whole wait: text sent to first audio, as heard on this PC', step.waitMs],
    ['Without the network to this PC: what lines are judged on', step.withoutNetworkMs ?? {}],
    ["Server's own part (ttfa_ms)", step.serverMs],
    ['The rest: network, gateway and anything ttfa_ms leaves out', step.outsideMs],
    ['Network ping, between lines', step.pingMs],
  ];
  const counts: [string, ReactNode, string][] = [
    ['Calls the live app would move', num(step.movedCalls), step.moves.length
      ? `${num(step.movedLines)} lines: ${step.moves.map(m => `${m.n} ${m.name}`).join(', ')}`
      : 'First audio over 1.2 s, a stall over 1.2 s with nothing left to play, or a failure'],
    ['Slow interruptions', num(step.slowStops), 'Not confirmed within 1 s, so the live app would replace the connection'],
    ['Lines with speech missing', num(step.incomplete), 'From the server\'s warnings. They count as failed'],
    ['Slow or lost pings', `${num(step.slowPings)} / ${num(step.lostPings)}`, `Of ${num(step.pings)}. Slow is 150 ms over the usual ping; lost is no answer in 2 s`],
    ['This PC, longest pause', step.pcChecked ? `${num(step.pcWorstMs)} ms` : '—', `${num(step.pcPauses)} pauses of 100 ms or more`],
  ];
  if (step.sessionsPeak > 0) {
    counts.push(['Most sessions at once', num(step.sessionsPeak), 'With ringing calls, if any']);
  }
  if (step.aheadLines > 0) {
    counts.push(['HTTP lines failed', `${num(step.aheadFailed)} of ${num(step.aheadLines)}`,
      `First audio p50 / p99: ${num(step.aheadFirstMs.p50)} / ${num(step.aheadFirstMs.p99)} ms. Fillers, greetings and some replies`]);
    counts.push(['Not ready in time', num(step.saidLive), 'Greetings and replies asked for over HTTP that the session said instead']);
  }
  return (
    <>
      <Block title={`${callsText(step.calls)}, every ${step.sliceS} seconds`}
        hint={`${utcClock(step.from)} to ${utcClock(end)} UTC. A line counts where it began.`}>
        <Timeline step={step} limitMs={limitMs} />
      </Block>

      <div className="engine-grid">
        <Block title="Where the wait goes (ms)" hint={hasServer ? "Each row is sorted separately, so the parts don't add up exactly." : 'This connection gives no server times.'}>
          <Table heads={['', 'p50', 'p90', 'p99', 'Max']} rows={waits.filter(([, p]) => p.p50 != null).map(([name, p]) => [name, ...times(p)])} />
        </Block>
        <Block title="Likely cause of each bad line" hint="Worked out from fixed rules. These are signs, not proof.">
          {step.bad ? <Table heads={['Cause', 'Lines', 'Share']} rows={causeRows(step.causes)} /> : <div className="foot-hint">No bad lines.</div>}
          {step.callCauses.length > 0 && <Table heads={['Cause', 'Calls that failed', 'Share']} rows={causeRows(step.callCauses)} />}
          {step.aheadCauses.length > 0 && <Table heads={['Cause', 'HTTP lines that failed', 'Share']} rows={causeRows(step.aheadCauses)} />}
        </Block>
      </div>

      {(step.spells.length > 0 || step.throughout) && (
        <Block title="Bad spells" hint={step.throughout ? 'Problems ran through most of this step, so there are no separate spells.' : 'Times are UTC, to match the server logs.'}>
          {step.spells.length > 0 && (
            <Table heads={['From', 'To', 'Bad lines', 'Calls', 'Voices', 'Slowest start ms', 'Most silence ms', 'Likely cause']}
              rows={step.spells.map(s => [utcClock(s.from), utcClock(s.to), `${num(s.bad)} of ${num(s.lines)}`, num(s.calls), num(s.voices),
                num(s.slowestMs), num(s.worstGapMs), <span title={s.causes.map(c => `${c.n} ${CAUSES[c.name] ?? c.name}`).join(', ')}>{CAUSES[s.cause] ?? s.cause}</span>])} />
          )}
        </Block>
      )}

      <div className="engine-grid">
        <Block title="Change over time" hint="Typical wait (p50) in the first and last third. A short bad spell hardly changes it.">
          {step.trend
            ? <Table heads={['First third ms', 'Last third ms', 'Result']}
                rows={[[num(step.trend.firstMs), num(step.trend.lastMs), { slower: 'Slower', faster: 'Faster', same: 'Steady' }[step.trend.change]]]} />
            : <div className="foot-hint">Too short to tell. It needs at least 3 minutes, and 50 lines in each of those thirds.</div>}
        </Block>
        <Block title="By kind of line">
          <Table heads={['', 'Lines', 'Good', 'Wait p50', 'p99']}
            rows={step.groups.map(g => [g.name, num(g.lines), pctOf(g.good, g.lines), num(g.firstMs.p50), num(g.firstMs.p99)])} />
        </Block>
      </div>

      <Block title="Live app, connection and this PC" hint="The live app's limits are provisional. Calls it would move stay on this server here, so the load doesn't drop.">
        <Table heads={['', 'Count', 'What it means']} rows={counts.map(([name, n, what]) => [name, <b>{n}</b>, what])} />
      </Block>
    </>
  );
}

/* ------------------------------------------------------------------ timeline chart */

const LEFT = 44;
const RIGHT = 10;
const BAD_TOP = 18;
const BAD_H = 52;
const WAIT_TOP = 102;
const WAIT_H = 110;
const HEIGHT = 234;

/** The smallest of the round numbers that fits. */
const roundUp = (v: number, steps: number[]) => steps.find(s => s >= v) ?? Math.ceil(v / 1000) * 1000;

/** A line that breaks where there is no value. */
function path(values: (number | undefined)[], x: (i: number) => number, y: (v: number) => number): string {
  let pen = 'M';
  return values.map((v, i) => {
    if (v == null) { pen = 'M'; return ''; }
    const part = `${pen}${x(i).toFixed(1)} ${y(v).toFixed(1)}`;
    pen = 'L';
    return part;
  }).join('');
}

function Timeline({ step, limitMs }: { step: StepAnalysis; limitMs: number }) {
  const box = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  const [at, setAt] = useState<number | null>(null);
  useEffect(() => {
    if (!box.current) return;
    const watch = new ResizeObserver(([e]) => setWidth(e.contentRect.width)); // 0 while the details are closed
    watch.observe(box.current);
    return () => watch.disconnect();
  }, []);

  const slices = step.timeline;
  const n = slices.length;
  // Lines are judged without the network to this PC. Older reports don't have that, so they show the whole wait.
  const judged = (c: TimeSlice) => c.withoutNetworkMs ?? c.firstMs;
  const noNet = slices.some(c => c.withoutNetworkMs);
  const waitName = noNet ? 'Wait without the network' : 'Whole wait';
  const band = Math.max(width - LEFT - RIGHT, 1) / n;
  const x = (i: number) => LEFT + (i + 0.5) * band;
  const bad = slices.map(s => (s.lines ? (100 * s.bad) / s.lines : 0));
  const badMax = roundUp(Math.max(...bad), [5, 10, 25, 50, 100]);
  const waitMax = roundUp(Math.max(limitMs * 1.1, ...slices.map(s => judged(s).p90 ?? 0)), [200, 400, 600, 800, 1000, 1500, 2000, 3000, 5000]);
  const badY = (v: number) => BAD_TOP + BAD_H * (1 - v / badMax);
  const waitY = (v: number) => WAIT_TOP + WAIT_H * (1 - v / waitMax);
  const hasServer = slices.some(s => s.serverMs.p90 != null);
  const bar = Math.min(Math.max(band - 2, 1.5), 24);
  const ticks = n > 1 ? [0, Math.floor((n - 1) / 2), n - 1] : [0];

  const move = (e: PointerEvent) => {
    const left = box.current?.getBoundingClientRect().left ?? 0;
    setAt(Math.min(Math.max(Math.floor((e.clientX - left - LEFT) / band), 0), n - 1));
  };
  const key = (e: KeyboardEvent) => {
    const next = { ArrowLeft: (at ?? n) - 1, ArrowRight: (at ?? -1) + 1, Home: 0, End: n - 1 }[e.key];
    if (next == null) return;
    e.preventDefault();
    setAt(Math.min(Math.max(next, 0), n - 1));
  };
  const s = at == null ? null : slices[at];

  return (
    <>
      <div className="chart-legend">
        <span><i className="key-bad" />Bad lines</span>
        <span><i className="key-wait" />{waitName} (p90)</span>
        {hasServer && <span><i className="key-server" />Server's own part (p90)</span>}
      </div>
      <div className="chart" ref={box} tabIndex={0} role="group" onPointerMove={move} onPointerLeave={() => setAt(null)}
        onKeyDown={key} onBlur={() => setAt(null)}
        aria-label={`Bad lines and waits every ${step.sliceS} seconds at ${callsText(step.calls)}. Use the arrow keys to read each point. The same figures are in the table below.`}>
        {width > 0 && (
          <svg width={width} height={HEIGHT} aria-hidden>
            <text x={LEFT} y={BAD_TOP - 7} className="chart-name">Bad lines, %</text>
            <text x={LEFT} y={WAIT_TOP - 9} className="chart-name">Wait before speech, ms</text>
            {[0, badMax].map(v => (
              <g key={v}>
                <line className="chart-grid" x1={LEFT} x2={width - RIGHT} y1={badY(v)} y2={badY(v)} />
                <text className="chart-tick" x={LEFT - 6} y={badY(v) + 3.5} textAnchor="end">{v}</text>
              </g>
            ))}
            {[0, waitMax / 2, waitMax].map(v => (
              <g key={v}>
                <line className="chart-grid" x1={LEFT} x2={width - RIGHT} y1={waitY(v)} y2={waitY(v)} />
                <text className="chart-tick" x={LEFT - 6} y={waitY(v) + 3.5} textAnchor="end">{v.toLocaleString('en-US')}</text>
              </g>
            ))}
            {bad.map((v, i) => v > 0 && (
              <rect key={i} className={`chart-bad ${i === at ? 'is-on' : ''}`} x={x(i) - bar / 2} width={bar}
                y={Math.min(badY(v), badY(0) - 1.5)} height={Math.max(badY(0) - badY(v), 1.5)} rx={Math.min(bar / 2, 2)} />
            ))}
            <line className="chart-limit" x1={LEFT} x2={width - RIGHT} y1={waitY(limitMs)} y2={waitY(limitMs)} />
            <text className="chart-limit-name" x={width - RIGHT} y={waitY(limitMs) - 4} textAnchor="end">Limit {limitMs} ms</text>
            {hasServer && <path className="chart-line chart-server" d={path(slices.map(c => c.serverMs.p90), x, waitY)} />}
            <path className="chart-line chart-wait" d={path(slices.map(c => judged(c).p90), x, waitY)} />
            {at != null && s && (
              <>
                <line className="chart-cross" x1={x(at)} x2={x(at)} y1={BAD_TOP} y2={WAIT_TOP + WAIT_H} />
                {s.serverMs.p90 != null && <circle className="chart-dot chart-dot-server" cx={x(at)} cy={waitY(s.serverMs.p90)} r={4} />}
                {judged(s).p90 != null && <circle className="chart-dot" cx={x(at)} cy={waitY(judged(s).p90!)} r={4} />}
              </>
            )}
            {ticks.map((t, i) => (
              <text key={t} className="chart-tick" x={x(t)} y={HEIGHT - 5} textAnchor={ticks.length === 1 ? 'middle' : (['start', 'middle', 'end'] as const)[i]}>
                {sliceClock(step, slices[t])}
              </text>
            ))}
          </svg>
        )}
        {at != null && s && (
          <div className="chart-tip" role="status" style={x(at) > width / 2 ? { right: width - x(at) + 10 } : { left: x(at) + 10 }}>
            <span className="mono">{sliceClock(step, s)} UTC</span>
            <span><i className="key-bad" /><b>{s.bad} of {s.lines}</b> bad</span>
            {s.bad > 0 && <span className="muted">{s.late} late, {s.gaps} with gaps, {s.failed} failed</span>}
            <span><i className="key-wait" /><b>{num(judged(s).p90)}</b> ms {waitName.toLowerCase()}</span>
            {noNet && <span className="muted">{num(s.firstMs.p90)} ms as heard on this PC</span>}
            {hasServer && <span><i className="key-server" /><b>{num(s.serverMs.p90)}</b> ms server</span>}
            <span className="muted">Slowest ping {s.pingMs < 0 ? '—' : `${num(s.pingMs)} ms`}{s.lost > 0 && `, ${s.lost} lost`}</span>
            {s.pcMs > 0 && <span className="muted">This PC paused for {num(s.pcMs)} ms</span>}
          </div>
        )}
      </div>
      <details className="chart-table">
        <summary>Show as a table ({fmtDuration(step.measuredS)})</summary>
        <div className="chart-table-body">
          <Table heads={['UTC', 'Lines', 'Bad', 'Late', 'Gaps', 'Failed', 'Wait p50', 'p90', 'Max', 'No network p90', 'Server p50', 'p90', 'Slowest ping', 'Lost pings', 'PC pause ms']}
            rows={slices.map(c => [sliceClock(step, c), c.lines, c.bad, c.late, c.gaps, c.failed, num(c.firstMs.p50), num(c.firstMs.p90), num(c.firstMs.max),
              num(c.withoutNetworkMs?.p90), num(c.serverMs.p50), num(c.serverMs.p90), c.pingMs < 0 ? '—' : num(c.pingMs), c.lost, c.pcMs])} />
        </div>
      </details>
    </>
  );
}
