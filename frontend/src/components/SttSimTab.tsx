import { useCallback, useEffect, useRef, useState } from 'react';
import { Download, Ear, Play, SlidersHorizontal, Square, TriangleAlert } from 'lucide-react';
import { download, fmtDuration, stamp } from '../api';
import { CHATTERBOX_VOICES, DEEPGRAM_MODELS, providerConfig } from '../providers';
import { CheckboxField, EmptyState, Field, HeaderActions, Ledger, SelectField, UnitBox, useConfirm, useToast } from '../ui';
import { STEP_TONE, StepsInput, TimeLeft, parseSteps, share, validSteps } from './CallSimTab';
import type { EnvInfo, Percentiles, Settings, SttPhaseSnapshot, SttSettings, SttSnapshot, SttStepSnapshot, SttTurn } from '../types';

const STT_FINISH_S = 8; // each step also waits for its last turns: the same as sttFinishS in backend/sttsim.go
const SHOWN_TURNS = 100;
// Upload per call: our own STT gets base64 JSON (a third more than the audio), Deepgram the raw audio.
export const ownMbps = (rate: number) => (rate * 2 * (4 / 3) + 20 * 60) * 8 / 1e6;
const DEEPGRAM_MBPS = (8000 * 2 * 8) / 1e6;
const DEEPGRAM_STT_MODELS = ['nova-3', 'nova-2'];
export const CALLER_DEEPGRAM_VOICES = DEEPGRAM_MODELS.slice(0, 6);

const p95 = (p?: Percentiles & { p95?: number }) => (p?.p50 != null ? `${p.p50} / ${p.p95 ?? '—'} / ${p.p99}` : '—');
const TURN_ORDER: Record<SttTurn['result'], number> = { failed: 0, missing: 1, slow: 2, good: 3 };
const RESULT_TEXT: Record<SttTurn['result'], string> = {
  good: 'Words wrong', slow: 'Slow', missing: 'No final words', failed: 'Call cut off',
};

function answer(ph: SttPhaseSnapshot): string {
  const at = (n: number) => `${n} ${n === 1 ? 'call' : 'calls'}`;
  if (ph.passed && ph.failedAt) return `Keeps up with ${at(ph.passed)} at once. Falls behind at ${ph.failedAt}.`;
  if (ph.passed) return `Keeps up with at least ${at(ph.passed)} at once${ph.status === 'done' ? ' (no tested step failed)' : ' so far'}.`;
  if (ph.failedAt) return `Doesn't keep up at ${at(ph.failedAt)}, the lowest step tested.`;
  if (ph.status === 'skipped') return 'Not run.';
  return ph.status === 'running' ? 'Measuring the first step…' : 'No result.';
}

function Ladder({ steps }: { steps: SttStepSnapshot[] }) {
  return (
    <div className="scroll-x">
      <div className="ladder" style={{ minWidth: steps.length * 84 }}>
        {steps.map((s, i) => (
          <div key={s.calls} className={`ladder-step is-${s.status} tone-${STEP_TONE[s.status]}`}>
            {i > 0 && <span className="ladder-line" />}
            <span className="ladder-node">{s.calls}</span>
            <span className="ladder-label">{s.status}</span>
            <span className="mono muted">{s.turns ? `${share(s.good, s.turns)} good` : s.status === 'skipped' ? 'not run' : '—'}</span>
          </div>
        ))}
      </div>
    </div>
  );
}

const flag = (n: number, tone: string) => (n ? `${tone} strong` : 'muted');

const COLUMNS: { head: string; title?: string; cell: (s: SttStepSnapshot) => string | number; tone?: (s: SttStepSnapshot) => string }[] = [
  { head: 'Turns', cell: s => s.turns, title: 'Caller lines measured' },
  { head: 'Good', cell: s => share(s.good, s.turns), tone: () => 'strong', title: 'Final words in time' },
  { head: 'Reply p50/95/99', cell: s => p95(s.replyMs), tone: () => 'mono-cell', title: 'In ms, from asking for the final words to getting them' },
  { head: 'After stop p50/95/99', cell: s => p95(s.afterMs), tone: () => 'mono-cell', title: 'In ms, from the caller stopping to the final words. Includes the live app\'s wait before it asks' },
  { head: 'First words p50/95', cell: s => (s.partialMs.p50 != null ? `${s.partialMs.p50} / ${s.partialMs.p95}` : '—'), tone: () => 'mono-cell', title: 'In ms, from the caller starting to the first partial words' },
  { head: 'Words right', cell: s => (s.wordErrPct == null ? '—' : `${(100 - s.wordErrPct).toFixed(1).replace(/\.0$/, '')}%`), tone: () => 'strong' },
  { head: 'Slow', cell: s => s.slow, tone: s => flag(s.slow, 'c-warn') },
  { head: 'No final', cell: s => s.missing + s.failed, tone: s => flag(s.missing + s.failed, 'c-err'), title: 'No final words within 1.5 s, or the call was cut off' },
  { head: 'Failed calls', cell: s => `${s.callsFailed} of ${s.attempts}`, tone: s => flag(s.callsFailed, 'c-err') },
  { head: 'Upload Mbit/s', cell: s => s.uploadMbps ?? '—' },
];

function StepTable({ steps }: { steps: SttStepSnapshot[] }) {
  const grid = { gridTemplateColumns: `70px 90px repeat(${COLUMNS.length}, minmax(0, 1fr))` };
  return (
    <div className="scroll-x">
      <div style={{ minWidth: 1640 }}>
        <div className="table-head sim-row" style={grid}>
          <span>Calls</span><span>Result</span>
          {COLUMNS.map(c => <span key={c.head} className="num" title={c.title}>{c.head}</span>)}
        </div>
        {steps.map(s => {
          const ran = s.turns > 0 || s.attempts > 0;
          return (
            <div className="sim-row sim-step" style={grid} key={s.calls}>
              <span className="sim-calls">{s.calls}</span>
              <Ledger tone={STEP_TONE[s.status]}>{s.status}</Ledger>
              {COLUMNS.map(c => (
                <span key={c.head} className={`num ${ran ? c.tone?.(s) ?? '' : 'muted'}`}>{ran ? c.cell(s) : '—'}</span>
              ))}
            </div>
          );
        })}
      </div>
    </div>
  );
}

const TURN_COLUMNS: (keyof SttTurn)[] = ['at', 'provider', 'calls', 'call', 'voice', 'result', 'problem', 'replyMs', 'afterMs', 'partialMs', 'wordErrors', 'words', 'said', 'heard'];

function turnsCsv(turns: SttTurn[]): string {
  const esc = (v: unknown) => `"${String(v ?? '').replace(/"/g, '""')}"`;
  return `﻿${[TURN_COLUMNS.join(','), ...turns.map(t => TURN_COLUMNS.map(c => esc(t[c])).join(','))].join('\r\n')}`;
}

function TurnTable({ turns }: { turns: SttTurn[] }) {
  return (
    <>
      <div className="scroll-x lines-table">
        <table>
          <thead><tr>{['Caller started (UTC)', 'Calls', 'Problem', 'Reply ms', 'After stop ms', 'Said', 'Heard'].map(h => <th key={h}>{h}</th>)}</tr></thead>
          <tbody>
            {turns.slice(0, SHOWN_TURNS).map((t, i) => (
              <tr key={i}>
                <td>{t.at.replace('T', ' ').replace('Z', '')}</td>
                <td>{t.calls}</td>
                <td className={`stt-problem ${t.result === 'good' || t.result === 'slow' ? 'c-warn' : 'c-err'}`}>
                  {t.problem || RESULT_TEXT[t.result]}{t.wordErrors > 0 && t.result !== 'good' ? ` · ${t.wordErrors} words wrong` : ''}
                </td>
                <td className="strong">{t.replyMs ?? '—'}</td>
                <td>{t.afterMs ?? '—'}</td>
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

export function SttSimTab({ active, settings, setSettings, env, callerLines, openSetup }: {
  active: boolean;
  settings: Settings;
  setSettings: (fn: (s: Settings) => Settings) => void;
  env: EnvInfo;
  callerLines: string[];
  openSetup: () => void; // the Providers page, showing Own STT
}) {
  const toast = useToast();
  const confirm = useConfirm();
  const [snap, setSnap] = useState<SttSnapshot | null>(null);
  const [lost, setLost] = useState(false);
  const [turns, setTurns] = useState<SttTurn[]>([]);
  const [showTurns, setShowTurns] = useState(false);
  const timer = useRef<number | undefined>(undefined);
  const stt = settings.stt;
  const update = (patch: Partial<SttSettings>) => setSettings(s => ({ ...s, stt: { ...s.stt, ...patch } }));

  const poll = useCallback(async () => {
    window.clearTimeout(timer.current);
    try {
      const res = await fetch('/api/sttsim/status');
      if (!res.ok || !res.headers.get('Content-Type')?.includes('json')) throw new Error(`HTTP ${res.status}`);
      const data: SttSnapshot = await res.json();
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
    fetch('/api/sttsim/turns')
      .then(r => { if (!r.ok) throw new Error(`HTTP ${r.status}`); return r.json(); })
      .then((d: { turns: SttTurn[] }) => { if (current) setTurns(d.turns); })
      .catch(e => { if (current) toast(`Could not load the turns to check (${(e as Error).message}). They are also in the saved report.`, 'error'); });
    return () => { current = false; };
  }, [finishedRun, toast]);

  // The plan.
  const ownSteps = parseSteps(stt.ownSteps);
  const dgSteps = parseSteps(stt.deepgramSteps);
  const chosen = [
    ...(stt.ownOn ? [{ id: 'own' as const, steps: ownSteps }] : []),
    ...(stt.deepgramOn ? [{ id: 'deepgram' as const, steps: dgSteps }] : []),
  ];
  const planOk = chosen.length > 0 && chosen.every(c => validSteps(c.steps));
  const stepS = Number(stt.ramp) + Number(stt.hold) + STT_FINISH_S;
  const planSeconds = chosen.reduce((n, c) => n + c.steps.length * stepS, 0);
  const peak = planOk ? Math.max(...chosen.map(c => Math.max(...c.steps))) : 0;
  const ownPeak = stt.ownOn && validSteps(ownSteps) ? ownSteps[ownSteps.length - 1] : 0;
  const dgPeak = stt.deepgramOn && validSteps(dgSteps) ? dgSteps[dgSteps.length - 1] : 0;
  const uploadMbps = Math.max(ownPeak * ownMbps(Number(stt.rate)), dgPeak * DEEPGRAM_MBPS);
  const dgMinutes = stt.deepgramOn && validSteps(dgSteps) ? Math.ceil(dgSteps.reduce((n, c) => n + c * (Number(stt.ramp) / 2 + Number(stt.hold) + STT_FINISH_S), 0) / 60) : 0;
  const voiceName = stt.voice === 'deepgram' ? 'Deepgram' : 'Chatterbox';
  const sttEnv = env.stt;
  const sttAddress = stt.url.trim() || sttEnv?.url || '';
  const sttHost = (() => { try { return new URL(sttAddress).host; } catch { return sttAddress; } })();
  const sttModel = stt.model.trim() || sttEnv?.model || 'nemotron-en';
  const sttKey = !!stt.apiKey.trim() || !!sttEnv?.apiKey;

  async function start() {
    if (!chosen.length) return toast('Tick at least one speech-to-text.');
    for (const c of chosen) {
      if (!validSteps(c.steps)) return toast('Enter whole numbers of calls from 1 to 1000, such as 10, 25, 50.', 'error');
    }
    if (stt.ownOn && !sttAddress) {
      openSetup();
      return toast('Enter the address of your own STT here first.', 'error');
    }
    if (callerLines.length < 10) return toast('test_cases.json has no callerLines. Add at least 10.', 'error');
    const targets = chosen.map(c => c.id === 'own'
      ? { provider: 'own', url: stt.url.trim(), apiKey: stt.apiKey.trim(), model: stt.model.trim(), rate: Number(stt.rate), insecure: stt.insecure, steps: c.steps }
      : { provider: 'deepgram', apiKey: settings.providers.deepgram.apiKey.trim(), model: stt.deepgramModel, steps: c.steps });
    const body = {
      options: {
        minCallS: Number(stt.minCall), maxCallS: Number(stt.maxCall), commitMs: Number(stt.commitMs), finalizeMs: Number(stt.finalizeMs),
        maxReplyMs: Number(stt.maxReply), goodPct: Number(stt.good), maxWerPct: Number(stt.maxWer), rampS: Number(stt.ramp),
        holdS: Number(stt.hold), stopOnFail: stt.stopOnFail,
      },
      voice: {
        provider: stt.voice,
        config: providerConfig(stt.voice, settings.providers[stt.voice]),
        voices: stt.voice === 'deepgram' ? CALLER_DEEPGRAM_VOICES : CHATTERBOX_VOICES,
      },
      lines: callerLines,
      targets,
    };
    const ok = await confirm({
      title: 'Start the STT simulation?',
      plan: chosen.map(c => ({ name: c.id === 'own' ? 'Own STT' : 'Deepgram STT', detail: c.steps.join(' → ') })),
      totals: [{ label: 'Takes up to', value: fmtDuration(planSeconds) }],
      description: (
        <>
          <span>
            First, {voiceName} speaks the {callerLines.length} caller lines once. They are kept in <code>outputs/stt_clips</code>,
            so later runs start straight away.
          </span>
          {stt.ownOn && (
            <span>
              Your STT key must allow at least <b>{ownPeak} sessions at once</b>, or you'll measure the key instead of the server.
              Upload needed: about <b>{Math.ceil(ownPeak * ownMbps(Number(stt.rate)))} Mbit/s</b>.
            </span>
          )}
          {stt.deepgramOn && <span>Deepgram is billed: about <b>{dgMinutes} minutes of audio</b>.</span>}
        </>
      ),
      warning: 'Run it when no real calls are using this server.',
      confirmLabel: 'Start simulation',
      confirmIcon: Play,
    });
    if (!ok) return;
    try {
      const res = await fetch('/api/sttsim/start', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
      if (!res.headers.get('Content-Type')?.includes('json')) {
        return toast('The running server is an older version. Close the app and start it again with start.bat.', 'error');
      }
      const data = await res.json();
      if (!res.ok) return toast(data.error || `HTTP ${res.status}`, 'error');
      setSnap(data);
      setLost(false);
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(poll, 1000);
      toast('STT simulation started', 'success');
    } catch (e) {
      toast(`Server not reachable (${(e as Error).message})`, 'error');
    }
  }

  async function stop() {
    const data = await fetch('/api/sttsim/stop', { method: 'POST' }).then(r => r.json()).catch(() => null);
    if (data) setSnap(data);
    else toast('Could not reach the server to stop the simulation.', 'error');
  }

  // The worst first: no words at all, then late, then words wrong. Each kind stays in time order.
  const shownTurns = [...turns].sort((a, b) => TURN_ORDER[a.result] - TURN_ORDER[b.result]);
  const phases = snap?.phases ?? [];
  const openNow = phases.reduce((n, ph) => n + ph.openNow, 0);
  const prep = snap?.running ? snap.prep : undefined;

  type NumberKey = 'minCall' | 'maxCall' | 'commitMs' | 'finalizeMs' | 'maxReply' | 'good' | 'maxWer' | 'ramp' | 'hold';
  const num = (key: NumberKey, label: string, min: number, max: number, fit = false) => (
    <input type="number" aria-label={label} min={min} max={max} value={stt[key]}
      style={fit ? { width: `${Math.max(2, stt[key].length)}ch` } : undefined}
      onChange={e => update({ [key]: e.target.value })} />
  );

  return (
    <>
      <HeaderActions show={active}>
        <button type="button" className="btn" disabled={!phases.length}
          onClick={() => download(`stt-simulation-${stamp()}.json`, JSON.stringify({ ...snap, turnsToCheck: turns }, null, 2), 'application/json')}>
          <Download size={14} />Export JSON
        </button>
      </HeaderActions>

      <div className="sim-top">
        <section className="card sim-settings">
          <div className="sim-providers">
            <div className="overline">Speech-to-text &amp; steps · calls open at once</div>
            <div id="f-stt-own" className={`sim-provider ${stt.ownOn ? '' : 'is-off'}`}>
              <span className="sim-provider-name">
                <CheckboxField className="check-strong" checked={stt.ownOn} onCheckedChange={v => update({ ownOn: v })}>Own STT</CheckboxField>
              </span>
              <StepsInput value={stt.ownSteps} disabled={!stt.ownOn} label="Add a step for own STT" onChange={v => update({ ownSteps: v })} />
            </div>
            <div id="f-stt-deepgram" className={`sim-provider ${stt.deepgramOn ? '' : 'is-off'}`}>
              <span className="sim-provider-name">
                <CheckboxField className="check-strong" checked={stt.deepgramOn} onCheckedChange={v => update({ deepgramOn: v })}>Deepgram STT</CheckboxField>
              </span>
              <StepsInput value={stt.deepgramSteps} disabled={!stt.deepgramOn} label="Add a step for Deepgram STT" onChange={v => update({ deepgramSteps: v })} />
              <SelectField className="select-mono select-conn" value={stt.deepgramModel} ariaLabel="Deepgram STT model" disabled={!stt.deepgramOn}
                onValueChange={v => update({ deepgramModel: v })} options={DEEPGRAM_STT_MODELS.map(m => ({ value: m, label: m }))} />
              <Ledger tone="warn">Billed</Ledger>
            </div>
          </div>

          {stt.ownOn && (
            <div className="stt-using">
              <span className="muted">Own STT</span>
              <span className={`mono stt-using-host ${sttHost ? '' : 'c-warn'}`}>{sttHost || 'no address yet'}</span>
              <span className="mono muted">{sttModel} · {Number(stt.rate) / 1000} kHz{sttKey ? '' : ' · no key'}</span>
              <button type="button" className="btn-link btn-link-sm" onClick={openSetup}>
                <SlidersHorizontal size={13} />Change in Providers
              </button>
            </div>
          )}

          <div className="sim-groups">
            <div className="sim-group">
              <div className="overline">Caller</div>
              <Field id="f-stt-voice" label="Caller voice" hint={`Speaks the ${callerLines.length} caller lines once.`}>
                <SelectField value={stt.voice} ariaLabel="Who speaks the caller lines" onValueChange={v => update({ voice: v as SttSettings['voice'] })}
                  options={[{ value: 'chatterbox', label: 'Chatterbox · 10 voices' }, { value: 'deepgram', label: 'Deepgram · 6 voices' }]} />
              </Field>
              <Field id="f-stt-length" label="Call length" hint="Random length in this range.">
                <UnitBox small unit="sec">
                  <span className="unit-range">
                    {num('minCall', 'Shortest call in seconds', 10, 3600, true)}<span>–</span>{num('maxCall', 'Longest call in seconds', 10, 3600, true)}
                  </span>
                </UnitBox>
              </Field>
            </div>
            <div className="sim-group">
              <div className="overline">Live app timing</div>
              <Field id="f-stt-commit" label="Own STT asks after" hint="Quiet after the caller. Live: 300.">
                <UnitBox small unit="ms">{num('commitMs', 'Own STT: quiet before asking for the words, ms', 100, 3000)}</UnitBox>
              </Field>
              <Field id="f-stt-finalize" label="Deepgram asks after" hint="Quiet after the caller. Live: 800.">
                <UnitBox small unit="ms">{num('finalizeMs', 'Deepgram: quiet before asking for the words, ms', 100, 3000)}</UnitBox>
              </Field>
            </div>
            <div className="sim-group">
              <div className="overline">Pass criteria</div>
              <Field id="f-stt-reply" label="Longest acceptable reply" hint="Asking → final words.">
                <UnitBox small unit="ms">{num('maxReply', 'Longest acceptable reply in milliseconds', 20, 1500)}</UnitBox>
              </Field>
              <Field id="f-stt-good" label="Good turns needed" hint="Final words in time.">
                <UnitBox small unit="%">{num('good', 'Good turns needed percent', 50, 100)}</UnitBox>
              </Field>
              <Field id="f-stt-wer" label="Most words wrong" hint="Missed, added or changed.">
                <UnitBox small unit="%">{num('maxWer', 'Most word errors allowed percent', 1, 100)}</UnitBox>
              </Field>
            </div>
            <div className="sim-group">
              <div className="overline">Timing per step</div>
              <Field id="f-stt-ramp" label="Ramp-up" hint="New calls start gradually.">
                <UnitBox small unit="sec">{num('ramp', 'Ramp-up seconds', 0, 600)}</UnitBox>
              </Field>
              <Field id="f-stt-hold" label="Measuring time" hint="Use 300+ for a final check.">
                <UnitBox small unit="sec">{num('hold', 'Measuring time in seconds', 30, 3600)}</UnitBox>
              </Field>
            </div>
          </div>

          <div className="sim-options">
            <span>
              <CheckboxField checked={stt.stopOnFail} onCheckedChange={v => update({ stopOnFail: v })}>Stop at the first failing step</CheckboxField>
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
            <div title="From this PC. Our own STT gets the audio as text (base64), a third bigger than the audio.">
              <span>Upload at the peak</span><b>{planOk ? `~ ${uploadMbps < 10 ? uploadMbps.toFixed(1) : Math.ceil(uploadMbps)} Mbit/s` : '—'}</b>
            </div>
            {stt.deepgramOn && <div><span>Deepgram audio</span><b>{dgMinutes ? `~ ${dgMinutes} min` : '—'}</b></div>}
            <div><span>Caller lines</span><b>{callerLines.length}</b></div>
          </div>
          <div className="sim-warning"><TriangleAlert size={14} /><span>Run when no real calls are using this server.</span></div>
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
              <button type="button" id="f-stt-start" className="btn btn-lg btn-primary" onClick={start}><Play size={14} />Start simulation</button>
            )}
          </div>
        </aside>
      </div>

      {snap?.prep?.error && <div className="card sim-errors">{snap.prep.error}</div>}

      {phases.map((ph, i) => {
        const failed = ph.steps.filter(s => s.reasons.length);
        const errors = ph.steps.filter(s => s.errors.length);
        const behind = ph.steps.filter(s => s.pcWorstMs >= 300);
        const last = i === phases.length - 1;
        const when = ph.status === 'done' && finishedRun ? `finished ${finishedRun.slice(11)}` : ph.status;
        return (
          <section className="card" key={ph.provider}>
            <div className="sim-result">
              <span className="overline" title={snap?.report ? `Report saved to outputs/${snap.report}` : undefined}>
                {ph.name} · {ph.model} · {ph.rate / 1000} kHz{ph.provider === 'own' && ph.host ? ` · ${ph.host}` : ''} · {when}
              </span>
              <div className="sim-answer">{answer(ph)}</div>
              {ph.summary.length > 0 && (
                <div className="stt-summary">{ph.summary.map((line, k) => <p key={k}>{line}</p>)}</div>
              )}
              <Ladder steps={ph.steps} />
              {failed.map(s => (
                <div className="why" key={s.calls}>
                  <b>Why {s.calls} failed</b>
                  {s.reasons.map(r => <span key={r}>{r}</span>)}
                </div>
              ))}
              {!ph.summary.length && behind.length > 0 && (
                <div className="note note-warn">
                  <TriangleAlert size={13} />This PC fell behind sending audio (up to {Math.max(...behind.map(s => s.pcWorstMs))} ms), so some slow turns may be its fault.
                </div>
              )}
            </div>
            <StepTable steps={ph.steps} />
            {errors.map(s => (
              <details className="sim-errors" key={s.calls} open>
                <summary>{s.calls} {s.calls === 1 ? 'call' : 'calls'}: errors</summary>
                <ul>{s.errors.map(([msg, n]) => <li key={msg}><b>{n} ×</b> {msg}</li>)}</ul>
              </details>
            ))}
            {last && finishedRun && (
              <div className="sim-foot">
                {turns.length > 0 ? (
                  <>
                    <button type="button" className="problems-btn" aria-expanded={showTurns} onClick={() => setShowTurns(v => !v)}>
                      {turns.length} {turns.length === 1 ? 'turn' : 'turns'} to check
                    </button>
                    <span className="foot-hint">Slow, missing or with words wrong. Times are UTC to match server logs.</span>
                  </>
                ) : <span className="problems-none">Every turn was on time with every word right</span>}
                <span className="grow" />
                {turns.length > 0 && (
                  <button type="button" className="btn btn-sm" onClick={() => download(`stt-turns-to-check-${stamp()}.csv`, turnsCsv(turns), 'text/csv;charset=utf-8')}>
                    <Download size={13} />Turns CSV
                  </button>
                )}
              </div>
            )}
            {last && showTurns && <TurnTable turns={shownTurns} />}
          </section>
        );
      })}
      {!phases.length && (
        <EmptyState icon={Ear} title="No STT simulation yet">
          Start one to find how many calls the speech-to-text can hear at once before the bot is late with what callers said.
        </EmptyState>
      )}
    </>
  );
}
