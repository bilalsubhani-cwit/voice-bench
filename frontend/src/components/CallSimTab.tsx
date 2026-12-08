import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react';
import { ToggleGroup } from 'radix-ui';
import { Columns3, Download, Phone, PhoneCall, Play, Square, TriangleAlert, X } from 'lucide-react';
import { download, fmtDuration, fmtLeft, stamp } from '../api';
import { CHATTERBOX_VOICES, PROVIDERS, providerConfig, providerName } from '../providers';
import { applyTagMode } from '../tags';
import { CheckboxField, EmptyState, Field, HeaderActions, Ledger, SelectField, UnitBox, useConfirm, useToast, type LedgerTone } from '../ui';
import { SimAnalysis } from './SimAnalysis';
import type {
  LineTrace, Percentiles, PhaseAnalysis, ProviderId, Settings, SimPhaseSnapshot, SimSettings, SimSnapshot, SimStepSnapshot, TestCase,
} from '../types';

// Not something an agent says in the middle of a live conversation.
const NOT_MID_CALL = ['Opening', 'Voicemail', 'Wrong person', 'Baseline (no tags)', 'Gateway checks'];
const ROUGH_BELOW = 100; // fewer lines than this is too few to trust a 95% threshold
const VOICE_WARN_FROM = 20; // don't warn about a voice on fewer lines: one late line would be enough
const ONE_CALL_LINE_S = 9; // a line plus the caller's answer
const SHOWN_LINES = 100;
const LINES_PER_CALL_MIN = 8.4; // measured with the call lines, 70% agent talk and 10% barge-in
const LINE_FINISH_S = 10; // each step also waits for its last lines to finish

const splitSteps = (s: string) => [...new Set(s.split(/[\s,;]+/).filter(Boolean))];
export const parseSteps = (s: string) => [...new Set(splitSteps(s).map(Number))].sort((a, b) => a - b);
export const validSteps = (steps: number[]) => steps.length > 0 && steps.every(n => Number.isInteger(n) && n >= 1 && n <= 2000);
const pct = (p?: Percentiles) => (p?.p50 != null ? `${p.p50} / ${p.p90} / ${p.p99}` : '—');
export const share = (n: number, of: number) => (of ? `${((100 * n) / of).toFixed(1).replace(/\.0$/, '')}%` : '—');

export const STEP_TONE: Record<SimStepSnapshot['status'], LedgerTone> = {
  waiting: 'dorm', ramping: 'run', measuring: 'run', finishing: 'run', passed: 'ok', failed: 'err', stopped: 'warn', skipped: 'dorm',
};

const CSV_COLUMNS: (keyof LineTrace)[] = [
  'result', 'textSentAt', 'flushSentAt', 'firstAudioAt', 'flushedAt', 'waitMs', 'withoutNetworkMs', 'afterFlushMs', 'serverMs', 'outsideMs', 'pingMs',
  'chars', 'spokenChars', 'firstSentence', 'voice', 'session', 'calls', 'call', 'line', 'cached', 'gaps', 'gapMs', 'gapsBetween', 'move', 'error', 'text',
];

function linesCsv(lines: LineTrace[]): string {
  const esc = (v: unknown) => `"${String(v ?? '').replace(/"/g, '""')}"`;
  return `﻿${[CSV_COLUMNS.join(','), ...lines.map(l => CSV_COLUMNS.map(c => esc(l[c])).join(','))].join('\r\n')}`;
}

function answer(ph: SimPhaseSnapshot, single: boolean): string {
  if (single) {
    const s = ph.steps[0];
    if (s.status === 'passed') return `One-call check passed: ${s.good} of ${s.lines} lines were good.`;
    if (s.status === 'failed') return `One-call check failed: ${s.good} of ${s.planned || s.lines} lines were good.`;
    return s.status === 'measuring' ? `One-call check: line ${Math.min(s.lines + 1, s.planned)} of ${s.planned}…` : `One-call check ${s.status}.`;
  }
  if (ph.passed && ph.failedAt) return `Handles ${ph.passed} calls at once. Fails at ${ph.failedAt}.`;
  if (ph.passed) return `Handles at least ${ph.passed} calls at once${ph.status === 'done' ? ' (no tested step failed)' : ' so far'}.`;
  if (ph.failedAt) return `Not manageable at ${ph.failedAt} ${ph.failedAt === 1 ? 'call' : 'calls'}, the lowest step tested.`;
  return ph.status === 'running' ? 'Measuring the first step…' : 'No result.';
}

/** Numbers of calls as removable chips. Saved as text such as "1, 10, 25". */
export function StepsInput({ value, onChange, disabled, label }: {
  value: string; onChange: (v: string) => void; disabled: boolean; label: string;
}) {
  const toast = useToast();
  const [draft, setDraft] = useState('');
  const steps = splitSteps(value);
  const save = (list: string[]) => onChange(list.join(', '));

  function commit() {
    const added = splitSteps(draft);
    if (!added.length) return setDraft('');
    if (!validSteps(added.map(Number))) return toast('Enter whole numbers of calls from 1 to 2000, such as 1, 10, 25.', 'error');
    setDraft('');
    save([...new Set([...steps, ...added.map(n => String(Number(n)))])].sort((a, b) => Number(a) - Number(b)));
  }

  return (
    <div className="steps">
      {steps.map(n => (
        <span key={n} className={`step-chip ${validSteps([Number(n)]) ? '' : 'is-bad'}`}>
          {n}
          <button type="button" disabled={disabled} aria-label={`Remove the ${n}-call step`} onClick={() => save(steps.filter(x => x !== n))}>
            <X size={11} />
          </button>
        </span>
      ))}
      <input value={draft} disabled={disabled} placeholder="Add step…" aria-label={label}
        onChange={e => setDraft(e.target.value)} onBlur={commit}
        onKeyDown={e => {
          if (e.key === 'Enter' || e.key === ',') { e.preventDefault(); commit(); }
          else if (e.key === 'Backspace' && !draft && steps.length) save(steps.slice(0, -1));
        }} />
    </div>
  );
}

/** Each step as a circle: green passed, red outline failed, dashed not run. */
function Ladder({ steps }: { steps: SimStepSnapshot[] }) {
  return (
    <div className="scroll-x">
      <div className="ladder" style={{ minWidth: steps.length * 84 }}>
        {steps.map((s, i) => (
          <div key={s.calls} className={`ladder-step is-${s.status} tone-${STEP_TONE[s.status]}`}>
            {i > 0 && <span className="ladder-line" />}
            <span className="ladder-node">{s.calls}</span>
            <span className="ladder-label">{s.status}</span>
            <span className="mono muted">{s.lines ? `${share(s.good, s.lines)} good` : s.status === 'skipped' ? 'not run' : '—'}</span>
          </div>
        ))}
      </div>
    </div>
  );
}

interface Column {
  head: string;
  cell: (s: SimStepSnapshot) => ReactNode;
  tone?: (s: SimStepSnapshot) => string;
  title?: (s: SimStepSnapshot) => string | undefined;
}

const flag = (n: number, tone: string) => (n ? `${tone} strong` : 'muted');

const MAIN_COLUMNS: Column[] = [
  { head: 'Open avg/pk', cell: s => `${s.openAvg} / ${s.openPeak}` },
  { head: 'Lines', cell: s => s.lines, title: s => (s.linesPerS == null ? undefined : `${s.linesPerS} per second`) },
  { head: 'Good', cell: s => share(s.good, s.lines), tone: () => 'strong' },
  {
    head: 'First audio p50/90/99', cell: s => pct(s.firstMs), tone: () => 'mono-cell',
    title: s => (s.serverFirstMs.p50 != null ? `In ms, as heard on this PC. The server's own figure: ${pct(s.serverFirstMs)}` : 'In ms, as heard on this PC'),
  },
  {
    head: 'Without network p50/90/99', cell: s => pct(s.withoutNetworkMs), tone: () => 'mono-cell',
    title: () => 'In ms: first audio minus the network trip to this PC. Lines are judged on this.',
  },
  {
    head: 'Late', cell: s => s.late, tone: s => flag(s.late, 'c-warn'),
    title: s => (s.networkLate ? `Another ${s.networkLate} were late only because of the network to this PC, so they count as on time` : undefined),
  },
  {
    head: 'Gaps', cell: s => s.gappy, tone: s => flag(s.gappy, 'c-err'),
    title: s => (s.gappy ? `Average ${Math.round(s.gapTotalMs / s.gappy)} ms. Between sentences: ${s.gapsBetween ?? '—'}` : undefined),
  },
  { head: 'Failed calls', cell: s => s.callsFailed, tone: s => (s.callsFailed ? 'c-err strong' : '') },
];

const EXTRA_COLUMNS: Column[] = [
  { head: 'Failed lines', cell: s => s.linesFailed, tone: s => flag(s.linesFailed, 'c-err') },
  { head: 'Calls with a problem', cell: s => (s.callsHeard ? `${s.callsAffected} of ${s.callsHeard}` : '—') },
  { head: 'Barge-in stop ms p50/90/99', cell: s => pct(s.stopMs), tone: () => 'mono-cell' },
  {
    head: 'Would move to Deepgram', cell: s => (s.movedCalls == null ? '—' : s.movedCalls), tone: s => flag(s.movedCalls ?? 0, 'c-warn'),
    title: () => 'Calls the live app would have moved. Its limits are provisional.',
  },
  { head: 'Agent talk', cell: s => (s.talkPct == null ? '—' : `${s.talkPct}%`) },
  { head: 'Connect ms p50/90/99', cell: s => pct(s.connectMs), tone: () => 'mono-cell', title: () => 'Not included in line times' },
  { head: 'Network ping ms p50/90/99', cell: s => pct(s.pingMs), tone: () => 'mono-cell' },
];

const COLUMN_COUNT = 2 + MAIN_COLUMNS.length + EXTRA_COLUMNS.length; // 2 = Calls and Result

function StepTable({ steps, all }: { steps: SimStepSnapshot[]; all: boolean }) {
  const columns = all ? [...MAIN_COLUMNS, ...EXTRA_COLUMNS] : MAIN_COLUMNS;
  const grid = { gridTemplateColumns: `70px 90px repeat(${columns.length}, minmax(0, 1fr))` };
  return (
    <div className="scroll-x">
      <div style={{ minWidth: all ? 2060 : 1040 }}>
        <div className="table-head sim-row" style={grid}>
          <span>Calls</span><span>Result</span>
          {columns.map(c => <span key={c.head} className="num">{c.head}</span>)}
        </div>
        {steps.map(s => {
          const ran = s.openPeak > 0 || s.lines > 0 || s.attempts > 0;
          return (
            <div className="sim-row sim-step" style={grid} key={s.calls}>
              <span className="sim-calls">{s.calls}</span>
              <Ledger tone={STEP_TONE[s.status]}>{s.status}</Ledger>
              {columns.map(c => (
                <span key={c.head} className={`num ${ran ? c.tone?.(s) ?? '' : 'muted'}`} title={ran ? c.title?.(s) : undefined}>
                  {ran ? c.cell(s) : '—'}
                </span>
              ))}
            </div>
          );
        })}
      </div>
    </div>
  );
}

/** Every voice (rows) at every step (columns). */
function VoiceTable({ steps, voices, goodPct }: { steps: SimStepSnapshot[]; voices: string[]; goodPct: number }) {
  const grid = { gridTemplateColumns: `110px repeat(${steps.length}, minmax(0, 1fr))` };
  return (
    <div className="scroll-x" id="sim-voice-results">
      <div style={{ minWidth: 110 + steps.length * 150 }}>
        <div className="table-head sim-row" style={grid}>
          <span>Voice</span>
          {steps.map(s => <span key={s.calls} className="num">{s.calls} {s.calls === 1 ? 'call' : 'calls'}</span>)}
        </div>
        <div className="sim-row sim-step" style={grid}>
          <span className="strong">Used</span>
          {steps.map(s => {
            const used = (s.voices ?? []).filter(v => v.lines > 0).length;
            return <span key={s.calls} className={`num ${used ? 'strong' : 'muted'}`}>{used ? `${used} of ${voices.length}` : '—'}</span>;
          })}
        </div>
        {voices.map(name => (
          <div className="sim-row sim-step sim-voice" style={grid} key={name}>
            <span className="mono">{name}</span>
            {steps.map(s => {
              const v = s.voices?.find(x => x.voice === name);
              if (!v || (!v.lines && !v.callsFailed)) return <span key={s.calls} className="num muted">—</span>;
              const low = v.lines >= VOICE_WARN_FROM && (100 * v.good) / v.lines < goodPct;
              return (
                <span key={s.calls} className="num"
                  title={`${v.calls} calls, ${v.callsFailed} failed calls. Lines: ${v.late} late, ${v.gappy} with gaps, ${v.linesFailed} failed. First audio p50/90/99: ${pct(v.firstMs)} ms`}>
                  <span className={low || !v.lines ? 'c-err strong' : 'strong'}>{v.lines ? `${share(v.good, v.lines)} good` : `${v.callsFailed} failed calls`}</span>
                  {v.lines > 0 && <span className="sim-voice-more">{v.lines} lines · {v.firstMs.p50 ?? '—'} ms</span>}
                </span>
              );
            })}
          </div>
        ))}
      </div>
    </div>
  );
}

const LINE_HEADS = [
  'Text sent (UTC)', 'Voice', 'Problem', 'Characters (first sentence)', 'Text to audio ms', 'Without network ms', 'Flush to audio ms',
  "Server's figure ms", 'Outside server ms', 'Network ping ms', 'Session',
];

const gapText = (l: LineTrace) =>
  `${l.gaps} ${l.gaps === 1 ? 'gap' : 'gaps'}, ${l.gapMs} ms${l.gapsBetween ? `, ${l.gapsBetween === l.gaps ? 'between sentences' : `${l.gapsBetween} between sentences`}` : ''}`;

function ProblemLines({ lines }: { lines: LineTrace[] }) {
  return (
    <>
      <div className="scroll-x lines-table">
        <table>
          <thead><tr>{LINE_HEADS.map(h => <th key={h}>{h}</th>)}</tr></thead>
          <tbody>
            {lines.slice(0, SHOWN_LINES).map((l, i) => (
              <tr key={i} title={l.text}>
                <td>{l.textSentAt.replace('T', ' ').replace('Z', '')}</td>
                <td>{l.voice || '—'}</td>
                <td className={l.result === 'late' ? 'c-warn' : 'c-err'}>{l.error || (l.result === 'gaps' ? gapText(l) : l.result)}</td>
                <td>{l.spokenChars} ({l.firstSentence})</td>
                <td>{l.waitMs ?? '—'}</td>
                <td className="strong">{l.withoutNetworkMs ?? '—'}</td>
                <td>{l.afterFlushMs ?? '—'}</td>
                <td>{l.serverMs ?? '—'}</td>
                <td>{l.outsideMs ?? '—'}</td>
                <td>{l.pingMs ?? '—'}</td>
                <td>{l.session || '—'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {lines.length > SHOWN_LINES && <div className="card-foot">Showing the first {SHOWN_LINES}. The CSV has all {lines.length}.</div>}
    </>
  );
}

/** How long a running simulation still needs. The server works it out, so a page refresh doesn't reset it. */
export function TimeLeft({ left, steps, unit = ['call', 'calls'] }: {
  left: NonNullable<SimSnapshot['timeLeft']>; steps: { calls: number; status: string }[]; unit?: [string, string];
}) {
  const now = steps.findIndex(s => ['ramping', 'measuring', 'finishing'].includes(s.status));
  const ends = new Date(Date.now() + left.totalS * 1000).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
  return (
    <div className="sim-left">
      <span>Time left</span>
      <b>{left.totalS < 1 ? 'Almost done' : `${left.upTo ? 'Up to' : 'About'} ${fmtLeft(left.totalS)}`}</b>
      {left.totalS >= 1 && <span>Ends around {ends}{left.upTo && ', or sooner if a step fails'}</span>}
      {steps.length > 1 && now >= 0 && (
        <span>
          Step {now + 1} of {steps.length} ({steps[now].calls} {steps[now].calls === 1 ? unit[0] : unit[1]}):{' '}
          {left.stepS < 1 ? 'almost done' : `about ${fmtLeft(left.stepS)} left`}
        </span>
      )}
    </div>
  );
}

/** The bot's lines: greetings first, then replies. */
export function callTexts(cases: TestCase[], short: boolean, shortOpeners: string[], shortReplies: string[]) {
  const all = cases.map(c => c.text);
  const pick = (keep: (c: TestCase) => boolean) => { const t = cases.filter(keep).map(c => c.text); return t.length ? t : all; };
  return {
    openers: short ? shortOpeners : pick(c => c.category === 'Opening'),
    replies: short ? shortReplies : pick(c => !NOT_MID_CALL.includes(c.category)),
  };
}

/** One provider's part of a call-simulation request. The full call simulation uses it too. */
export function simPhase(settings: Settings, id: ProviderId, openers: string[], replies: string[], steps: number[], live: boolean, voices: string[]) {
  const ps = settings.providers[id];
  const texts = (list: string[]) => [...new Set(list.map(t => applyTagMode(t, ps.tagMode)).filter(Boolean))];
  return {
    provider: id,
    protocol: id === 'deepgram' ? 'deepgram' : live ? 'sessions' : settings.sim.protocol,
    config: providerConfig(id, ps),
    openers: texts(openers),
    lines: texts(replies),
    steps,
    voices,
  };
}

/** The Call simulation page's options, as the server takes them. */
export function simOptions(sim: SimSettings, single: boolean, live: boolean) {
  return {
    minCallS: Number(sim.minCall), maxCallS: Number(sim.maxCall), talkPct: Number(sim.talk), bargePct: Number(sim.barge),
    maxWaitMs: Number(sim.maxWait), goodPct: Number(sim.good), rampS: Number(sim.ramp), holdS: Number(sim.hold),
    fresh: sim.fresh, stopOnFail: sim.stopOnFail, singleCall: single,
    ...(live ? {
      liveApp: true, audioRate: Number(sim.liveRate), ringS: Number(sim.ring), answeredPct: Number(sim.answered),
      fillers: Math.round(Number(sim.fillers)), httpPct: Number(sim.http),
    } : {}),
  };
}

export function CallSimTab({ active, settings, setSettings, cases, shortOpeners, shortReplies }: {
  active: boolean;
  settings: Settings;
  setSettings: (fn: (s: Settings) => Settings) => void;
  cases: TestCase[];
  shortOpeners: string[]; // greetings and replies that start with a short sentence
  shortReplies: string[];
}) {
  const toast = useToast();
  const confirm = useConfirm();
  const [snap, setSnap] = useState<SimSnapshot | null>(null);
  const [lost, setLost] = useState(false);
  const [lines, setLines] = useState<LineTrace[]>([]);
  const [analysis, setAnalysis] = useState<PhaseAnalysis[]>([]);
  const [noAnalysis, setNoAnalysis] = useState(''); // why it couldn't be loaded
  const [showLines, setShowLines] = useState(false);
  const [allColumns, setAllColumns] = useState(false);
  const timer = useRef<number | undefined>(undefined);
  const sim = settings.sim;

  const update = (patch: Partial<SimSettings>) => setSettings(s => ({ ...s, sim: { ...s.sim, ...patch } }));

  const poll = useCallback(async () => {
    window.clearTimeout(timer.current);
    try {
      const res = await fetch('/api/callsim/status');
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const data: SimSnapshot = await res.json();
      setSnap(data);
      setLost(false);
      if (data.running) timer.current = window.setTimeout(poll, 1000);
    } catch {
      setLost(true);
    }
  }, []);
  useEffect(() => { poll(); return () => window.clearTimeout(timer.current); }, [poll]); // resumes a running simulation after reload

  // Line timelines are fetched once a run ends; they are too big for the once-a-second status.
  const finishedRun = snap && !snap.running ? snap.finishedAt : null; // "running" ends only once the analysis is ready
  useEffect(() => {
    setLines([]);
    setShowLines(false);
    setAnalysis([]);
    setNoAnalysis('');
    if (!finishedRun) return;
    let current = true;
    fetch('/api/callsim/analysis')
      .then(async r => {
        // A server from before the analysis answers with the page itself.
        if (!r.headers.get('Content-Type')?.includes('json')) throw new Error('the running server is an older version. Close the app and start it again with start.bat');
        if (!r.ok) throw new Error(`HTTP ${r.status}`);
        return r.json();
      })
      .then((d: { analysis: { phases: PhaseAnalysis[] } | null }) => { if (current) setAnalysis(d.analysis?.phases ?? []); })
      .catch(e => { if (current) setNoAnalysis((e as Error).message); });
    fetch('/api/callsim/lines')
      .then(r => { if (!r.ok) throw new Error(`HTTP ${r.status}`); return r.json(); })
      .then((d: { lines: LineTrace[] }) => { if (current) setLines(d.lines); })
      .catch(e => { if (current) toast(`Could not load the line timings (${(e as Error).message}). They are also in the saved report.`, 'error'); });
    return () => { current = false; };
  }, [finishedRun, toast]);

  // What this plan asks of the server and of the API key.
  const chosen = PROVIDERS.filter(p => sim.on[p.id]);
  const avgCall = (Number(sim.minCall) + Number(sim.maxCall)) / 2;
  const planSteps = chosen.flatMap(p => parseSteps(sim.steps[p.id]));
  const planOk = chosen.length > 0 && chosen.every(p => validSteps(parseSteps(sim.steps[p.id])));
  const live = sim.liveApp && sim.on.chatterbox;
  const ring = live ? Number(sim.ring) : 0;
  const answered = live ? Math.max(Number(sim.answered), 5) / 100 : 1;
  const cbSteps = parseSteps(sim.steps.chatterbox);
  const planSeconds = planSteps.length * (Number(sim.ramp) + Number(sim.hold) + LINE_FINISH_S) + (live ? cbSteps.length * 1.5 * ring : 0);
  const cbMax = validSteps(cbSteps) ? cbSteps[cbSteps.length - 1] : 0;
  // New calls in the busiest minute: the biggest ramp plus replacements for calls that end.
  const newCalls = cbMax && avgCall > 0
    ? Math.max(...cbSteps.map((n, i) => n - (cbSteps[i - 1] ?? 0) + (n * 60) / avgCall)) : 0;
  const newPerMinute = Math.ceil(newCalls / answered); // unanswered calls open sessions too
  // Match live app: ringing calls hold sessions as well. A ramp can have most of its calls ringing at once.
  // Calls start and ring at random, so the peak is higher than the average: allow 10% more.
  const peakSessions = !cbMax || !(avgCall > 0) ? 0 : Math.ceil(1.1 * Math.max(...cbSteps.map((n, i) => {
    const before = cbSteps[i - 1] ?? 0;
    const ringing = (calls: number) => (calls * ring) / avgCall / answered;
    const atOnce = Math.min(1, ring / Math.max(Number(sim.ramp), 1));
    return Math.max(n + ringing(n), before + ringing(before) + (n - before) * (atOnce / answered + 1 - atOnce));
  })));
  const requestsPerMinute = newPerMinute
    + (live ? Math.ceil(newCalls * (1 + Number(sim.fillers)) + (cbMax * LINES_PER_CALL_MIN * Number(sim.http)) / 100) : 0);

  const voices = CHATTERBOX_VOICES.filter(v => sim.voices.includes(v));
  const oneCallLines = shortReplies.length + 1;
  const oneCallTime = fmtDuration(oneCallLines * ONE_CALL_LINE_S);

  async function start(single: boolean) {
    const used = single ? PROVIDERS.filter(p => p.id === 'chatterbox') : chosen;
    if (!used.length) return toast('Tick at least one provider.');
    for (const p of single ? [] : used) {
      if (!validSteps(parseSteps(sim.steps[p.id]))) return toast(`${p.name}: enter whole numbers of calls from 1 to 2000, such as 1, 10, 25.`, 'error');
    }
    const short = single || sim.shortStart;
    if (short && (!shortOpeners.length || !shortReplies.length)) {
      return toast('test_cases.json has no callOpeners or callReplies. Add them, or untick "Start replies with a short sentence".', 'error');
    }
    const { openers, replies } = callTexts(cases, short, shortOpeners, shortReplies);
    const phases = used.map(p => simPhase(settings, p.id, openers, replies, single ? [1] : parseSteps(sim.steps[p.id]),
      live && !single, p.id === 'chatterbox' && !single ? voices : []));
    const options = simOptions(sim, single, live && !single);

    const ok = await confirm(single ? {
      title: 'Start the one-call check?',
      plan: [{ name: providerName('chatterbox'), detail: `1 call, ${oneCallLines} different lines` }],
      totals: [{ label: 'Takes about', value: oneCallTime }],
      description: (
        <>
          <span>The call stays open for every line, in real time. Nobody interrupts, and the call length setting isn't used.</span>
          <span>Check that the key on the Providers page is <b>your app's key</b>, not the load-test key. This page can't tell them apart.</span>
        </>
      ),
      confirmLabel: 'Start one-call check',
      confirmIcon: Phone,
    } : {
      title: 'Start the call simulation?',
      plan: phases.map(ph => ({ name: providerName(ph.provider), detail: ph.steps.join(' → ') })),
      totals: [{ label: 'Takes up to', value: fmtDuration(planSeconds) }],
      description: (
        <>
          {sim.on.chatterbox && (
            <span>
              {voices.length
                ? <>Each Chatterbox call keeps one voice. New calls take turns: <b>{voices.join(', ')}</b>.</>
                : <>Every Chatterbox call uses the voice on the Providers page.</>}
            </span>
          )}
          {sim.on.chatterbox && (
            <span>
              {live
                ? <>Your Chatterbox key must allow about <b>{peakSessions} open sessions</b> and <b>{requestsPerMinute} requests per minute</b> ({newPerMinute} new sessions and the rest HTTP lines),</>
                : <>Your Chatterbox key must allow at least <b>{cbMax} open calls</b> and about <b>{newPerMinute} new sessions per minute</b>,</>} or you'll measure the key's limit instead of the GPU. It also has a parallel-sentence limit. Ask the TTS admin to raise all three.
            </span>
          )}
          {live && <span><b>Match live app</b> is on for Chatterbox. Don't compare these results directly with runs that had it off.</span>}
          {sim.on.deepgram && <span>Deepgram is billed, and your plan limits how many calls can be open.</span>}
        </>
      ),
      warning: 'Run it when no real calls are using this server.',
      confirmLabel: 'Start simulation',
      confirmIcon: Play,
    });
    if (!ok) return;
    try {
      const res = await fetch('/api/callsim/start', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ options, phases }),
      });
      const data = await res.json();
      if (!res.ok) return toast(data.error || `HTTP ${res.status}`, 'error');
      setSnap(data);
      setLost(false);
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(poll, 1000);
      if (phases.some(ph => ph.voices.length) && !(data as SimSnapshot).phases?.some(ph => ph.voices)) {
        return toast('The running server is an older version and ignored your voices. Stop this run, close the app and start it again with start.bat.', 'error');
      }
      if (live && !single && !(data as SimSnapshot).options?.liveApp) {
        return toast('The running server is an older version and ignored Match live app. Stop this run, close the app and start it again with start.bat.', 'error');
      }
      toast(single ? 'One-call check started' : `Call simulation started · step 1 of ${planSteps.length}`, 'success');
    } catch (e) {
      toast(`Server not reachable (${(e as Error).message})`, 'error');
    }
  }

  async function stop() {
    const data = await fetch('/api/callsim/stop', { method: 'POST' }).then(r => r.json()).catch(() => null);
    if (data) setSnap(data);
    else toast('Could not reach the server to stop the simulation.', 'error');
  }

  const phases = snap?.phases ?? [];
  const single = !!snap?.options?.singleCall;
  const problems = lines.filter(l => l.result !== 'ok');
  const openNow = phases.reduce((n, ph) => n + ph.openNow, 0);

  type NumberKey = 'minCall' | 'maxCall' | 'talk' | 'barge' | 'maxWait' | 'good' | 'ramp' | 'hold' | 'ring' | 'answered' | 'fillers' | 'http';
  const num = (key: NumberKey, label: string, min: number, max: number, fit = false) => (
    <input type="number" aria-label={label} min={min} max={max} value={sim[key]}
      style={fit ? { width: `${Math.max(2, sim[key].length)}ch` } : undefined}
      onChange={e => update({ [key]: e.target.value })} />
  );

  return (
    <>
      <HeaderActions show={active}>
        <button type="button" id="f-sim-export" className="btn" disabled={!phases.length}
          onClick={() => download(`tts-call-simulation-${stamp()}.json`, JSON.stringify(analysis.length ? { ...snap, analysis: { phases: analysis } } : snap, null, 2), 'application/json')}>
          <Download size={14} />Export JSON
        </button>
      </HeaderActions>

      <div className="sim-top">
        <section className="card sim-settings">
          <div className="sim-providers">
            <div className="overline">Providers &amp; steps · calls open at once</div>
            {[...PROVIDERS].reverse().map(p => {
              const on = sim.on[p.id];
              return (
                <div key={p.id} id={`f-sim-${p.id}-steps`} className={`sim-provider ${on ? '' : 'is-off'}`}>
                  <span className="sim-provider-name">
                    <CheckboxField className="check-strong" checked={on}
                      onCheckedChange={v => update({ on: { ...sim.on, [p.id]: v } as Record<ProviderId, boolean> })}>{p.name}</CheckboxField>
                  </span>
                  <StepsInput value={sim.steps[p.id]} disabled={!on} label={`Add a step for ${p.name}`}
                    onChange={v => update({ steps: { ...sim.steps, [p.id]: v } })} />
                  {p.id === 'chatterbox' ? (
                    <div id="f-sim-protocol" title={live ? 'The live app always uses /v1/sessions.' : 'Pick the one your phone system uses.'}>
                      <SelectField className="select-mono select-conn" value={live ? 'sessions' : sim.protocol} ariaLabel="Chatterbox connection" disabled={!on || live}
                        onValueChange={v => update({ protocol: v as SimSettings['protocol'] })}
                        options={[{ value: 'sessions', label: 'Asterisk · /v1/sessions' }, { value: 'deepgram', label: 'LiveKit · /v1/speak' }]} />
                    </div>
                  ) : (
                    <SelectField className="select-mono select-conn" value="speak" ariaLabel="Deepgram connection" disabled={!on}
                      onValueChange={() => {}} options={[{ value: 'speak', label: 'Deepgram · /v1/speak' }]} />
                  )}
                  {p.id === 'deepgram' && <Ledger tone="warn">Billed</Ledger>}
                </div>
              );
            })}
            <div id="f-sim-voices" className={`sim-provider ${sim.on.chatterbox ? '' : 'is-off'}`}>
              <span className="sim-provider-name">Chatterbox voices</span>
              <ToggleGroup.Root type="multiple" className="voice-picker" aria-label="Chatterbox voices" disabled={!sim.on.chatterbox}
                value={voices} onValueChange={v => update({ voices: v })}>
                {CHATTERBOX_VOICES.map(v => <ToggleGroup.Item key={v} value={v} className="chip">{v}</ToggleGroup.Item>)}
              </ToggleGroup.Root>
              <button type="button" className="btn-link" disabled={!sim.on.chatterbox}
                onClick={() => update({ voices: voices.length === CHATTERBOX_VOICES.length ? [] : CHATTERBOX_VOICES })}>
                {voices.length === CHATTERBOX_VOICES.length ? 'Clear' : 'Select all'}
              </button>
              <span className="field-hint sim-voice-hint">
                {voices.length ? 'Each call keeps one voice. New calls take turns. The one-call check uses the Providers voice.'
                  : 'None selected: every call uses the voice on the Providers page.'}
              </span>
            </div>
          </div>

          <div className="sim-groups">
            <div className="sim-group">
              <div className="overline">Call shape</div>
              <Field id="f-sim-length" label="Call length" hint="Random length in this range.">
                <UnitBox small unit="sec">
                  <span className="unit-range">
                    {num('minCall', 'Shortest call in seconds', 5, 3600, true)}<span>–</span>{num('maxCall', 'Longest call in seconds', 5, 3600, true)}
                  </span>
                </UnitBox>
              </Field>
              <Field id="f-sim-talk" label="Agent talk time" hint="Caller's turns fill the rest.">
                <UnitBox small unit="%">{num('talk', 'Agent talk time percent', 10, 95)}</UnitBox>
              </Field>
              <Field id="f-sim-barge" label="Barge-in" hint="Caller talks over the agent.">
                <UnitBox small unit="% lines">{num('barge', 'Barge-in, percent of lines', 0, 100)}</UnitBox>
              </Field>
            </div>
            <div className="sim-group">
              <div className="overline">Pass criteria</div>
              <Field id="f-sim-wait" label="Longest acceptable wait" hint="Text sent → first audio." title="STT and LLM time come on top.">
                <UnitBox small unit="ms">{num('maxWait', 'Longest acceptable wait in milliseconds', 50, 10000)}</UnitBox>
              </Field>
              <Field id="f-sim-good" label="Good lines needed" hint="On time and with no gaps.">
                <UnitBox small unit="%">{num('good', 'Good lines needed percent', 50, 100)}</UnitBox>
              </Field>
            </div>
            <div className="sim-group">
              <div className="overline">Timing per step</div>
              <Field id="f-sim-ramp" label="Ramp-up" hint="New calls start gradually.">
                <UnitBox small unit="sec">{num('ramp', 'Ramp-up seconds', 0, 600)}</UnitBox>
              </Field>
              <Field id="f-sim-hold" label="Measuring time" hint="Use 300+ for a final check.">
                <UnitBox small unit="sec">{num('hold', 'Measuring time in seconds', 30, 3600)}</UnitBox>
              </Field>
            </div>
          </div>

          <div className="sim-options">
            <span id="f-sim-fresh" title="Chatterbox: a random seed skips the cache">
              <CheckboxField checked={sim.fresh} onCheckedChange={v => update({ fresh: v })}>
                Fresh audio for every line<span className="muted">random seed</span>
              </CheckboxField>
            </span>
            <span id="f-sim-short">
              <CheckboxField checked={sim.shortStart} onCheckedChange={v => update({ shortStart: v })}>
                Start replies with a short sentence<span className="muted">&lt; 40 chars</span>
              </CheckboxField>
            </span>
            <span>
              <CheckboxField checked={sim.stopOnFail} onCheckedChange={v => update({ stopOnFail: v })}>Stop at the first failing step</CheckboxField>
            </span>
            <span id="f-sim-live" title="Chatterbox only. The one-call check never uses it.">
              <CheckboxField checked={sim.liveApp} onCheckedChange={v => update({ liveApp: v })}>
                Match live app<span className="muted">ringing, HTTP lines, live audio</span>
              </CheckboxField>
            </span>
          </div>
          {live && (
            <div className="sim-live">
              <Field label="Audio" hint="Must match ENGINE_MEDIA_FORMAT.">
                <SelectField className="select-mono" value={sim.liveRate} ariaLabel="Live app audio" onValueChange={v => update({ liveRate: v })}
                  options={[{ value: '24000', label: '24 kHz · slin24' }, { value: '16000', label: '16 kHz · slin16' }, { value: '8000', label: '8 kHz · slin' }]} />
              </Field>
              <Field label="Ringing time" hint="Average. Holds a session.">
                <UnitBox small unit="sec">{num('ring', 'Average ringing time in seconds', 0, 60)}</UnitBox>
              </Field>
              <Field label="Calls answered" hint="The rest ring, then end.">
                <UnitBox small unit="%">{num('answered', 'Calls answered percent', 5, 100)}</UnitBox>
              </Field>
              <Field label="Fillers per call" hint="Over HTTP, 3 at once. 0 = all saved.">
                <UnitBox small unit="lines">{num('fillers', 'Filler lines per call', 0, 30)}</UnitBox>
              </Field>
              <Field label="Replies over HTTP" hint="Late replies. Greetings always are.">
                <UnitBox small unit="%">{num('http', 'Replies over HTTP percent', 0, 100)}</UnitBox>
              </Field>
              <span className="field-hint sim-live-note">
                The ringing, answered, filler and reply numbers are starting guesses. Replace them with averages from your real calls.
              </span>
            </div>
          )}
        </section>

        <aside className="card sim-run">
          <div className="sim-run-head">This run</div>
          {snap?.running && !snap.stopping && !lost && snap.timeLeft && (
            <TimeLeft left={snap.timeLeft} steps={phases.flatMap(ph => ph.steps)} />
          )}
          <div className="sim-plan">
            <div><span>Takes up to</span><b>{planOk && planSeconds > 0 ? fmtDuration(planSeconds) : '—'}</b></div>
            <div><span>Peak open calls</span><b>{planOk ? Math.max(...planSteps) : '—'}</b></div>
            {live && (
              <div title="Chatterbox only. Calls talking, plus calls still ringing.">
                <span>Peak sessions</span><b>{peakSessions > 0 ? `~ ${peakSessions}` : '—'}</b>
              </div>
            )}
            <div title="Chatterbox only. Its key must allow this many, plus the peak open calls. It also has a parallel-sentence limit.">
              <span>New sessions / min</span><b>{sim.on.chatterbox && newPerMinute > 0 ? `~ ${newPerMinute}` : '—'}</b>
            </div>
            {live && (
              <div title="Chatterbox only. New sessions and HTTP lines both count towards the key's requests per minute.">
                <span>Requests / min</span><b>{requestsPerMinute > 0 ? `~ ${requestsPerMinute}` : '—'}</b>
              </div>
            )}
            <div><span>Steps</span><b>{planSteps.length}</b></div>
            {sim.on.chatterbox && <div><span>Chatterbox voices</span><b>{voices.length || 1}</b></div>}
          </div>
          <div className="sim-warning"><TriangleAlert size={14} /><span>Run when no real calls are using this server.</span></div>
          <div className="sim-actions">
            <span role="status">
              {lost ? <Ledger tone="err" title="Restart the Go server and refresh.">Server not responding</Ledger>
                : snap?.running ? (
                  <Ledger tone="run">{snap.stopping ? 'Hanging up' : `Running · ${openNow} ${openNow === 1 ? 'call' : 'calls'} open`}</Ledger>
                ) : null}
            </span>
            {snap?.running ? (
              <button type="button" className="btn btn-lg btn-stop" disabled={snap.stopping} onClick={stop}><Square size={12} />Stop</button>
            ) : (
              <>
                <button type="button" id="f-sim-start" className="btn btn-lg btn-primary" onClick={() => start(false)}>
                  <Play size={14} />Start simulation
                </button>
                <button type="button" id="f-sim-single" className="btn btn-one-call" onClick={() => start(true)}
                  title={`One Chatterbox call that stays open for ${oneCallLines} different lines (about ${oneCallTime}) and records the timing of each`}>
                  <Phone size={14} />One-call check · {oneCallLines} lines
                </button>
              </>
            )}
          </div>
        </aside>
      </div>

      {phases.map((ph, i) => {
        const failed = ph.steps.filter(s => s.reasons.length);
        const cached = ph.steps.reduce((n, s) => n + s.cached, 0);
        const errors = ph.steps.filter(s => s.errors.length);
        const rough = ph.steps.filter(s => (s.calls === ph.passed || s.calls === ph.failedAt) && s.lines < ROUGH_BELOW);
        const showProblems = i === phases.length - 1 && lines.length > 0; // line timings cover the whole run
        const goodPct = snap?.options?.goodPct ?? 95;
        const runVoices = ph.voices ?? [];
        const weak = ph.steps.flatMap(s => (s.voices ?? [])
          .filter(v => v.lines >= VOICE_WARN_FROM && (100 * v.good) / v.lines < goodPct)
          .map(v => `${v.voice} at ${s.calls} ${s.calls === 1 ? 'call' : 'calls'} (${share(v.good, v.lines)})`));
        const found = analysis.find(a => a.provider === ph.provider);
        const when = ph.status === 'done' && finishedRun ? `finished ${finishedRun.slice(11)}` : ph.status;
        return (
          <section className="card" key={ph.provider}>
            <div className="sim-result">
              <span className="overline" title={snap?.report ? `Report saved to outputs/${snap.report}` : undefined}>
                {ph.name} · {ph.protocol === 'sessions' ? '/v1/sessions' : '/v1/speak'}{snap?.options?.liveApp && ph.provider === 'chatterbox' && ' · matches live app'} · {when}
              </span>
              <div className="sim-answer">{answer(ph, single)}</div>
              <Ladder steps={ph.steps} />
              {failed.map(s => (
                <div className="why" key={s.calls}>
                  <b>{single ? 'Why it failed' : `Why ${s.calls} failed`}</b>
                  {s.reasons.map(r => <span key={r}>{r}</span>)}
                </div>
              ))}
              {!found && rough.length > 0 && (
                <div className="foot-hint">
                  Rough result: only {rough.map(s => `${s.lines} lines at ${s.calls} ${s.calls === 1 ? 'call' : 'calls'}`).join(' and ')}.
                  Measure each step for longer (at least {ROUGH_BELOW} lines) before relying on it.
                </div>
              )}
              {runVoices.length > 1 && weak.length > 0 && (
                <div className="note note-warn"><TriangleAlert size={13} />Voices with less than {goodPct}% good lines: {weak.join(', ')}.</div>
              )}
              {ph.voiceNote && (
                <div className="note note-warn">
                  <TriangleAlert size={13} />{ph.voiceNote}. The results show the voices we asked for, so ask the TTS admin to confirm them.
                </div>
              )}
              {!found && cached > 0 && (
                <div className="note note-warn">
                  <TriangleAlert size={13} />{cached} lines came from the server's cache, so real capacity may be lower than shown.
                </div>
              )}
            </div>
            {found && <SimAnalysis key={finishedRun} analysis={found} limitMs={snap?.options?.maxWaitMs ?? 500} />}
            {noAnalysis && <div className="sim-errors">No analysis: {noAnalysis}.</div>}
            <StepTable steps={ph.steps} all={allColumns} />
            {runVoices.length > 1 && <VoiceTable steps={ph.steps} voices={runVoices} goodPct={goodPct} />}
            {errors.map(s => (
              <details className="sim-errors" key={s.calls} open>
                <summary>{s.calls} {s.calls === 1 ? 'call' : 'calls'}: errors and warnings</summary>
                <ul>{s.errors.map(([msg, n]) => <li key={msg}><b>{n} ×</b> {msg}</li>)}</ul>
              </details>
            ))}
            <div className="sim-foot">
              {showProblems && (problems.length > 0 ? (
                <>
                  <button type="button" className="problems-btn" aria-expanded={showLines}
                    title={showLines ? 'Hide these lines' : 'Show these lines'} onClick={() => setShowLines(v => !v)}>
                    {problems.length} {problems.length === 1 ? 'line' : 'lines'} with a problem
                  </button>
                  <span className="foot-hint">Times are UTC to match server logs.</span>
                </>
              ) : <span className="problems-none">No late lines, gaps or failures</span>)}
              <span className="grow" />
              <button type="button" className="btn-link" onClick={() => setAllColumns(v => !v)}>
                <Columns3 size={14} />{allColumns ? 'Fewer columns' : `All ${COLUMN_COUNT} columns`}
              </button>
              {showProblems && single && (
                <button type="button" className="btn btn-sm"
                  onClick={() => download(`tts-all-lines-${stamp()}.csv`, linesCsv(lines), 'text/csv;charset=utf-8')}>
                  <Download size={13} />All {lines.length} lines CSV
                </button>
              )}
              {showProblems && problems.length > 0 && (
                <button type="button" className="btn btn-sm"
                  onClick={() => download(`tts-problem-lines-${stamp()}.csv`, linesCsv(problems), 'text/csv;charset=utf-8')}>
                  <Download size={13} />Problem lines CSV
                </button>
              )}
            </div>
            {showProblems && showLines && <ProblemLines lines={problems} />}
          </section>
        );
      })}
      {!phases.length && (
        <EmptyState icon={PhoneCall} title="No simulation yet">
          Start one to find how many calls the voice holds before callers notice. A one-call check takes about {oneCallTime}.
        </EmptyState>
      )}
    </>
  );
}
