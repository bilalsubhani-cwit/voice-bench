import { useCallback, useEffect, useRef, useState } from 'react';
import { Download, Headset, Play, SlidersHorizontal, Square, TriangleAlert } from 'lucide-react';
import { download, fmtDuration, stamp } from '../api';
import { CHATTERBOX_VOICES, providerConfig } from '../providers';
import { CheckboxField, EmptyState, Field, HeaderActions, Ledger, UnitBox, useConfirm, useToast } from '../ui';
import { STEP_TONE, StepsInput, TimeLeft, callTexts, parseSteps, share, simOptions, simPhase, validSteps } from './CallSimTab';
import { CALLER_DEEPGRAM_VOICES, ownMbps } from './SttSimTab';
import type { EnvInfo, FullSettings, FullSnapshot, FullTurn, PercentilesP95, Settings, SimPhaseSnapshot, SimStepSnapshot, TestCase } from '../types';

const FINISH_S = 10; // each step also waits for its last turns: a bot line plus the caller's answer
const SHOWN_TURNS = 100;

const p3 = (p?: PercentilesP95) => (p?.p50 != null ? `${p.p50} / ${p.p95 ?? '—'} / ${p.p99}` : '—');
const p2 = (p?: PercentilesP95) => (p?.p50 != null ? `${p.p50} / ${p.p95 ?? '—'}` : '—');
const hostOf = (url: string) => { try { return new URL(url).host; } catch { return url; } };

const TURN_ORDER: Record<FullTurn['result'], number> = { failed: 0, 'no final': 1, slow: 2, gaps: 3, good: 4 };
const RESULT_TEXT: Record<FullTurn['result'], string> = {
  failed: 'Failed', 'no final': 'No final words', slow: 'Caller waited too long', gaps: "Gaps in the bot's voice", good: 'Words wrong',
};

function answer(ph: SimPhaseSnapshot): string {
  const at = (n: number) => `${n} ${n === 1 ? 'call' : 'calls'}`;
  if (ph.passed && ph.failedAt) return `Holds ${at(ph.passed)} together. Falls behind at ${ph.failedAt}.`;
  if (ph.passed) return `Holds at least ${at(ph.passed)} together${ph.status === 'done' ? ' (no tested step failed)' : ' so far'}.`;
  if (ph.failedAt) return `Doesn't keep up at ${at(ph.failedAt)}, the lowest step tested.`;
  if (ph.status === 'skipped') return 'Not run.';
  return ph.status === 'running' ? 'Measuring the first step…' : 'No result.';
}

function Ladder({ steps }: { steps: SimStepSnapshot[] }) {
  return (
    <div className="scroll-x">
      <div className="ladder" style={{ minWidth: steps.length * 84 }}>
        {steps.map((s, i) => (
          <div key={s.calls} className={`ladder-step is-${s.status} tone-${STEP_TONE[s.status]}`}>
            {i > 0 && <span className="ladder-line" />}
            <span className="ladder-node">{s.calls}</span>
            <span className="ladder-label">{s.status}</span>
            <span className="mono muted">{s.full?.turns ? `${share(s.full.good, s.full.turns)} good` : s.status === 'skipped' ? 'not run' : '—'}</span>
          </div>
        ))}
      </div>
    </div>
  );
}

const flag = (n: number, tone: string) => (n ? `${tone} strong` : 'muted');
type Full = NonNullable<SimStepSnapshot['full']>;

const COLUMNS: { head: string; title?: string; cell: (f: Full, s: SimStepSnapshot) => string | number; tone?: (f: Full) => string }[] = [
  { head: 'Turns', cell: f => f.turns, title: 'Caller answers measured' },
  { head: 'Good', cell: f => share(f.good, f.turns), tone: () => 'strong', title: 'Caller waited within the limit, the bot had no gaps and the words came in time' },
  { head: 'Caller wait p50/95/99', cell: f => p3(f.waitMs), tone: () => 'mono-cell', title: 'In ms, from the caller stopping to the bot\'s first sound' },
  { head: 'STT p50/95', cell: f => p2(f.sttReplyMs), tone: () => 'mono-cell', title: 'In ms, from asking for the words to getting them' },
  { head: 'Voice start p50/95', cell: f => p2(f.ttsFirstMs), tone: () => 'mono-cell', title: 'In ms, from asking for the bot\'s reply to its first sound' },
  { head: 'Gaps', cell: f => f.gappy, tone: f => flag(f.gappy, 'c-warn'), title: 'Turns where the bot\'s voice had gaps' },
  { head: 'Words right', cell: f => (f.wordErrPct == null ? '—' : `${(100 - f.wordErrPct).toFixed(1).replace(/\.0$/, '')}%`), tone: () => 'strong' },
  { head: 'No final', cell: f => f.noFinal + f.failed, tone: f => flag(f.noFinal + f.failed, 'c-err'), title: 'No final words within 1.5 s, or the turn failed' },
  { head: 'Failed calls', cell: (_, s) => `${s.callsFailed} of ${s.attempts}`, tone: () => '' },
  { head: 'Upload Mbit/s', cell: f => f.uploadMbps ?? '—' },
];

function StepTable({ steps }: { steps: SimStepSnapshot[] }) {
  const grid = { gridTemplateColumns: `70px 90px repeat(${COLUMNS.length}, minmax(0, 1fr))` };
  return (
    <div className="scroll-x">
      <div style={{ minWidth: 1640 }}>
        <div className="table-head sim-row" style={grid}>
          <span>Calls</span><span>Result</span>
          {COLUMNS.map(c => <span key={c.head} className="num" title={c.title}>{c.head}</span>)}
        </div>
        {steps.map(s => {
          const f = s.full;
          const ran = !!f && (f.turns > 0 || s.attempts > 0);
          return (
            <div className="sim-row sim-step" style={grid} key={s.calls}>
              <span className="sim-calls">{s.calls}</span>
              <Ledger tone={STEP_TONE[s.status]}>{s.status}</Ledger>
              {COLUMNS.map(c => (
                <span key={c.head} className={`num ${ran ? c.head === 'Failed calls' ? flag(s.callsFailed, 'c-err') : c.tone?.(f!) ?? '' : 'muted'}`}>
                  {ran ? c.cell(f!, s) : '—'}
                </span>
              ))}
            </div>
          );
        })}
      </div>
    </div>
  );
}

const TURN_COLUMNS: (keyof FullTurn)[] = ['at', 'calls', 'call', 'voice', 'result', 'problem', 'waitMs', 'sttReplyMs', 'ttsFirstMs', 'wordErrors', 'words', 'said', 'heard'];

function turnsCsv(turns: FullTurn[]): string {
  const esc = (v: unknown) => `"${String(v ?? '').replace(/"/g, '""')}"`;
  return `﻿${[TURN_COLUMNS.join(','), ...turns.map(t => TURN_COLUMNS.map(c => esc(t[c])).join(','))].join('\r\n')}`;
}

function TurnTable({ turns }: { turns: FullTurn[] }) {
  return (
    <>
      <div className="scroll-x lines-table">
        <table>
          <thead><tr>{['Caller started (UTC)', 'Calls', 'Problem', 'Caller wait ms', 'STT ms', 'Voice ms', 'Said', 'Heard'].map(h => <th key={h}>{h}</th>)}</tr></thead>
          <tbody>
            {turns.slice(0, SHOWN_TURNS).map((t, i) => (
              <tr key={i}>
                <td>{t.at.replace('T', ' ').replace('Z', '')}</td>
                <td>{t.calls}</td>
                <td className={`stt-problem ${t.result === 'failed' || t.result === 'no final' ? 'c-err' : 'c-warn'}`}>
                  {t.problem || RESULT_TEXT[t.result]}{t.wordErrors > 0 && t.result !== 'good' ? ` · ${t.wordErrors} words wrong` : ''}
                </td>
                <td className="strong">{t.waitMs ?? '—'}</td>
                <td>{t.sttReplyMs ?? '—'}</td>
                <td>{t.ttsFirstMs ?? '—'}</td>
                <td className="stt-said">{t.said}</td>
                <td className="stt-said">{t.heard || '(nothing)'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {turns.length > SHOWN_TURNS && <div className="card-foot">Showing the first {SHOWN_TURNS}. The CSV has all {turns.length}.</div>}
    </>
  );
}

export function FullCallTab({ active, settings, setSettings, env, cases, shortOpeners, shortReplies, callerLines, go }: {
  active: boolean;
  settings: Settings;
  setSettings: (fn: (s: Settings) => Settings) => void;
  env: EnvInfo;
  cases: TestCase[];
  shortOpeners: string[];
  shortReplies: string[];
  callerLines: string[];
  go: (to: 'stt' | 'calls') => void; // Providers › Own STT, or the Call simulation page
}) {
  const toast = useToast();
  const confirm = useConfirm();
  const [snap, setSnap] = useState<FullSnapshot | null>(null);
  const [lost, setLost] = useState(false);
  const [turns, setTurns] = useState<FullTurn[]>([]);
  const [showTurns, setShowTurns] = useState(false);
  const timer = useRef<number | undefined>(undefined);
  const full = settings.full;
  const sim = settings.sim;
  const stt = settings.stt;
  const update = (patch: Partial<FullSettings>) => setSettings(s => ({ ...s, full: { ...s.full, ...patch } }));

  const poll = useCallback(async () => {
    window.clearTimeout(timer.current);
    try {
      const res = await fetch('/api/fullcall/status');
      if (!res.ok || !res.headers.get('Content-Type')?.includes('json')) throw new Error(`HTTP ${res.status}`);
      const data: FullSnapshot = await res.json();
      setSnap(data);
      setLost(false);
      if (data.running) timer.current = window.setTimeout(poll, 1000);
    } catch {
      setLost(true);
    }
  }, []);
  useEffect(() => { poll(); return () => window.clearTimeout(timer.current); }, [poll]);

  const finishedRun = snap && !snap.running ? snap.finishedAt : null;
  useEffect(() => {
    setTurns([]);
    setShowTurns(false);
    if (!finishedRun) return;
    let current = true;
    fetch('/api/fullcall/turns')
      .then(r => { if (!r.ok) throw new Error(`HTTP ${r.status}`); return r.json(); })
      .then((d: { turns: FullTurn[] }) => { if (current) setTurns(d.turns); })
      .catch(e => { if (current) toast(`Could not load the turns to check (${(e as Error).message}). They are also in the saved report.`, 'error'); });
    return () => { current = false; };
  }, [finishedRun, toast]);

  // What the run will use: the voice as on the Call simulation page, the STT as on Providers.
  const live = sim.liveApp;
  const voices = CHATTERBOX_VOICES.filter(v => sim.voices.includes(v));
  const voiceHost = hostOf(settings.providers.chatterbox.url.trim() || env.chatterbox?.url || '');
  const sttAddress = stt.url.trim() || env.stt?.url || '';
  const sttModel = stt.model.trim() || env.stt?.model || 'nemotron-en';
  const steps = parseSteps(full.steps);
  const planOk = validSteps(steps);
  const peak = planOk ? steps[steps.length - 1] : 0;
  const planSeconds = steps.length * (Number(full.ramp) + Number(full.hold) + FINISH_S) + (live ? steps.length * 1.5 * Number(sim.ring) : 0);
  const uploadMbps = peak * ownMbps(Number(stt.rate));
  const limit = Number(full.maxWait) + Number(full.thinkingMs);

  async function start() {
    if (!planOk) return toast('Enter whole numbers of calls from 1 to 2000, such as 10, 25, 50.', 'error');
    if (!sttAddress) {
      go('stt');
      return toast('Enter the address of your own STT here first.', 'error');
    }
    if (callerLines.length < 10) return toast('test_cases.json has no callerLines. Add at least 10.', 'error');
    if (sim.shortStart && (!shortOpeners.length || !shortReplies.length)) {
      return toast('test_cases.json has no callOpeners or callReplies. Untick "Start replies with a short sentence" on the Call simulation page.', 'error');
    }
    const { openers, replies } = callTexts(cases, sim.shortStart, shortOpeners, shortReplies);
    const body = {
      sim: {
        options: {
          ...simOptions(sim, false, live),
          minCallS: Number(full.minCall), maxCallS: Number(full.maxCall), rampS: Number(full.ramp), holdS: Number(full.hold),
          stopOnFail: full.stopOnFail, bargePct: 0,
        },
        phases: [simPhase(settings, 'chatterbox', openers, replies, steps, live, voices)],
      },
      full: {
        thinkingMs: Number(full.thinkingMs), maxWaitMs: Number(full.maxWait), goodPct: Number(full.good), maxWerPct: Number(full.maxWer),
        commitMs: Number(stt.commitMs), sttMaxReplyMs: Number(stt.maxReply),
      },
      stt: { url: stt.url.trim(), apiKey: stt.apiKey.trim(), model: stt.model.trim(), rate: Number(stt.rate), insecure: stt.insecure },
      voice: {
        provider: stt.voice,
        config: providerConfig(stt.voice, settings.providers[stt.voice]),
        voices: stt.voice === 'deepgram' ? CALLER_DEEPGRAM_VOICES : CHATTERBOX_VOICES,
      },
      lines: callerLines,
    };
    const ok = await confirm({
      title: 'Start the full call simulation?',
      plan: [{ name: 'Voice + speech-to-text', detail: steps.join(' → ') }],
      totals: [{ label: 'Takes up to', value: fmtDuration(planSeconds) }],
      description: (
        <>
          <span>
            Each call opens the voice and the speech-to-text together. The bot speaks, a recorded caller answers, and the bot
            replies once the words are back{Number(full.thinkingMs) > 0 ? ` and ${full.thinkingMs} ms of thinking time has passed` : ''}.
          </span>
          <span>
            Both keys must allow at least <b>{peak} sessions at once</b>, or you'll measure the keys instead of the servers.
            Upload needed: about <b>{Math.ceil(uploadMbps)} Mbit/s</b>.
          </span>
        </>
      ),
      warning: 'Run it when no real calls are using these servers.',
      confirmLabel: 'Start simulation',
      confirmIcon: Play,
    });
    if (!ok) return;
    try {
      const res = await fetch('/api/fullcall/start', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
      if (!res.headers.get('Content-Type')?.includes('json')) {
        return toast('The running server is an older version. Close the app and start it again with start.bat.', 'error');
      }
      const data = await res.json();
      if (!res.ok) return toast(data.error || `HTTP ${res.status}`, 'error');
      setSnap(data);
      setLost(false);
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(poll, 1000);
      toast('Full call simulation started', 'success');
    } catch (e) {
      toast(`Server not reachable (${(e as Error).message})`, 'error');
    }
  }

  async function stop() {
    const data = await fetch('/api/fullcall/stop', { method: 'POST' }).then(r => r.json()).catch(() => null);
    if (data) setSnap(data);
    else toast('Could not reach the server to stop the simulation.', 'error');
  }

  const shownTurns = [...turns].sort((a, b) => TURN_ORDER[a.result] - TURN_ORDER[b.result]);
  const phases = snap?.phases ?? [];
  const openNow = phases.reduce((n, ph) => n + ph.openNow, 0);
  const prep = snap?.running ? snap.prep : undefined;

  type NumberKey = 'thinkingMs' | 'maxWait' | 'good' | 'maxWer' | 'minCall' | 'maxCall' | 'ramp' | 'hold';
  const num = (key: NumberKey, label: string, min: number, max: number, fit = false) => (
    <input type="number" aria-label={label} min={min} max={max} value={full[key]}
      style={fit ? { width: `${Math.max(2, full[key].length)}ch` } : undefined}
      onChange={e => update({ [key]: e.target.value })} />
  );

  return (
    <>
      <HeaderActions show={active}>
        <button type="button" className="btn" disabled={!phases.length}
          onClick={() => download(`full-call-simulation-${stamp()}.json`, JSON.stringify({ ...snap, turnsToCheck: turns }, null, 2), 'application/json')}>
          <Download size={14} />Export JSON
        </button>
      </HeaderActions>

      <div className="sim-top">
        <section className="card sim-settings">
          <div className="sim-providers">
            <div className="overline">Steps · calls open at once</div>
            <div id="f-full-steps" className="sim-provider">
              <span className="sim-provider-name"><b>Voice + speech-to-text</b></span>
              <StepsInput value={full.steps} disabled={false} label="Add a step" onChange={v => update({ steps: v })} />
            </div>
          </div>

          <div className="stt-using">
            <span className="muted">Voice</span>
            <span className={`mono stt-using-host ${voiceHost ? '' : 'c-warn'}`}>{voiceHost || 'no address yet'}</span>
            <span className="mono muted">
              {live ? 'Match live app' : 'sessions'} · {voices.length ? `${voices.length} ${voices.length === 1 ? 'voice' : 'voices'}` : 'voice from Providers'}
            </span>
            <button type="button" className="btn-link btn-link-sm" onClick={() => go('calls')}>
              <SlidersHorizontal size={13} />Set on Call simulation
            </button>
          </div>
          <div className="stt-using">
            <span className="muted">Own STT</span>
            <span className={`mono stt-using-host ${sttAddress ? '' : 'c-warn'}`}>{hostOf(sttAddress) || 'no address yet'}</span>
            <span className="mono muted">{sttModel} · {Number(stt.rate) / 1000} kHz · asks after {stt.commitMs} ms</span>
            <button type="button" className="btn-link btn-link-sm" onClick={() => go('stt')}>
              <SlidersHorizontal size={13} />Change in Providers
            </button>
          </div>

          <div className="sim-groups">
            <div className="sim-group">
              <div className="overline">Calls</div>
              <Field id="f-full-thinking" label="Thinking time" hint="Stands in for your LLM. 0 = voice and STT only.">
                <UnitBox small unit="ms">{num('thinkingMs', 'Thinking time in milliseconds', 0, 10000)}</UnitBox>
              </Field>
              <Field id="f-full-length" label="Call length" hint="Random length in this range.">
                <UnitBox small unit="sec">
                  <span className="unit-range">
                    {num('minCall', 'Shortest call in seconds', 10, 3600, true)}<span>–</span>{num('maxCall', 'Longest call in seconds', 10, 3600, true)}
                  </span>
                </UnitBox>
              </Field>
            </div>
            <div className="sim-group">
              <div className="overline">Pass criteria</div>
              <Field id="f-full-wait" label="Longest caller wait" hint={`Caller stops → bot's first sound.${Number(full.thinkingMs) > 0 ? ` Plus thinking: ${limit} ms.` : ''}`}>
                <UnitBox small unit="ms">{num('maxWait', 'Longest acceptable caller wait in milliseconds', 100, 20000)}</UnitBox>
              </Field>
              <Field id="f-full-good" label="Good turns needed" hint="On time, no gaps, words back.">
                <UnitBox small unit="%">{num('good', 'Good turns needed percent', 50, 100)}</UnitBox>
              </Field>
              <Field id="f-full-wer" label="Most words wrong" hint="Missed, added or changed.">
                <UnitBox small unit="%">{num('maxWer', 'Most word errors allowed percent', 1, 100)}</UnitBox>
              </Field>
            </div>
            <div className="sim-group">
              <div className="overline">Timing per step</div>
              <Field id="f-full-ramp" label="Ramp-up" hint="New calls start gradually.">
                <UnitBox small unit="sec">{num('ramp', 'Ramp-up seconds', 0, 600)}</UnitBox>
              </Field>
              <Field id="f-full-hold" label="Measuring time" hint="Use 300+ for a final check.">
                <UnitBox small unit="sec">{num('hold', 'Measuring time in seconds', 30, 3600)}</UnitBox>
              </Field>
            </div>
          </div>

          <div className="sim-options">
            <span>
              <CheckboxField checked={full.stopOnFail} onCheckedChange={v => update({ stopOnFail: v })}>Stop at the first failing step</CheckboxField>
            </span>
          </div>
        </section>

        <aside className="card sim-run">
          <div className="sim-run-head">This run</div>
          {prep && (
            <div className="sim-left">
              <span>Making the caller lines</span>
              <b>{prep.done} of {prep.total}</b>
              <span>Only the first run with a voice takes this long.</span>
            </div>
          )}
          {snap?.running && !snap.stopping && !lost && !prep && snap.timeLeft && (
            <TimeLeft left={snap.timeLeft} steps={phases.flatMap(ph => ph.steps)} />
          )}
          <div className="sim-plan">
            <div><span>Takes up to</span><b>{planOk ? fmtDuration(planSeconds) : '—'}</b></div>
            <div><span>Peak open calls</span><b>{planOk ? peak : '—'}</b></div>
            <div title="From this PC: the callers' audio to the speech-to-text.">
              <span>Upload at the peak</span><b>{planOk ? `~ ${uploadMbps < 10 ? uploadMbps.toFixed(1) : Math.ceil(uploadMbps)} Mbit/s` : '—'}</b>
            </div>
            <div><span>Caller lines</span><b>{callerLines.length}</b></div>
          </div>
          <div className="sim-warning"><TriangleAlert size={14} /><span>Run when no real calls are using these servers.</span></div>
          <div className="sim-actions">
            <span role="status">
              {lost ? <Ledger tone="err" title="Restart the Go server and refresh.">Server not responding</Ledger>
                : snap?.running ? (
                  <Ledger tone="run">{snap.stopping ? 'Hanging up' : prep ? 'Preparing' : `Running · ${openNow} ${openNow === 1 ? 'call' : 'calls'} open`}</Ledger>
                ) : null}
            </span>
            {snap?.running ? (
              <button type="button" className="btn btn-lg btn-stop" disabled={snap.stopping} onClick={stop}><Square size={12} />Stop</button>
            ) : (
              <button type="button" id="f-full-start" className="btn btn-lg btn-primary" onClick={start}><Play size={14} />Start simulation</button>
            )}
          </div>
        </aside>
      </div>

      {snap?.prep?.error && <div className="card sim-errors">{snap.prep.error}</div>}

      {phases.map(ph => {
        const failed = ph.steps.filter(s => s.reasons.length);
        const errors = ph.steps.filter(s => s.errors.length);
        const when = ph.status === 'done' && finishedRun ? `finished ${finishedRun.slice(11)}` : ph.status;
        return (
          <section className="card" key={ph.provider}>
            <div className="sim-result">
              <span className="overline" title={snap?.report ? `Report saved to outputs/${snap.report}` : undefined}>
                {ph.name} + Own STT · {snap?.stt.model} · {snap?.stt.host} · {when}
              </span>
              <div className="sim-answer">{answer(ph)}</div>
              {!!snap?.summary.length && (
                <div className="stt-summary">{snap.summary.map((line, k) => <p key={k}>{line}</p>)}</div>
              )}
              <Ladder steps={ph.steps} />
              {failed.map(s => (
                <div className="why" key={s.calls}>
                  <b>Why {s.calls} failed</b>
                  {s.reasons.map(r => <span key={r}>{r}</span>)}
                </div>
              ))}
            </div>
            <StepTable steps={ph.steps} />
            {errors.map(s => (
              <details className="sim-errors" key={s.calls} open>
                <summary>{s.calls} {s.calls === 1 ? 'call' : 'calls'}: errors</summary>
                <ul>{s.errors.map(([msg, n]) => <li key={msg}><b>{n} ×</b> {msg}</li>)}</ul>
              </details>
            ))}
            {finishedRun && (
              <div className="sim-foot">
                {turns.length > 0 ? (
                  <>
                    <button type="button" className="problems-btn" aria-expanded={showTurns} onClick={() => setShowTurns(v => !v)}>
                      {turns.length} {turns.length === 1 ? 'turn' : 'turns'} to check
                    </button>
                    <span className="foot-hint">Slow, failed or with words wrong. Times are UTC to match server logs.</span>
                  </>
                ) : <span className="problems-none">Every turn was on time with every word right</span>}
                <span className="grow" />
                {turns.length > 0 && (
                  <button type="button" className="btn btn-sm" onClick={() => download(`full-call-turns-to-check-${stamp()}.csv`, turnsCsv(turns), 'text/csv;charset=utf-8')}>
                    <Download size={13} />Turns CSV
                  </button>
                )}
              </div>
            )}
            {showTurns && <TurnTable turns={shownTurns} />}
          </section>
        );
      })}
      {!phases.length && (
        <EmptyState icon={Headset} title="No full call simulation yet">
          Start one to find how many calls your voice and speech-to-text can hold together, and how long callers wait for the bot.
        </EmptyState>
      )}
    </>
  );
}
