import { useEffect, useState } from 'react';
import { Download, MessagesSquare, Play, SlidersHorizontal, Square, TriangleAlert } from 'lucide-react';
import { download, fmtDuration, stamp } from '../api';
import { AGENT_SCRIPT, CALLER_SCRIPT, CHATTERBOX_VOICES, providerConfig } from '../providers';
import { CheckboxField, EmptyState, Field, HeaderActions, Ledger, SelectField, UnitBox, useConfirm, useToast } from '../ui';
import { StepsInput, TimeLeft, parseSteps, share, validSteps } from './CallSimTab';
import { LlmPicker, hostOf, llmById, llmTarget } from './LlmSetup';
import { Ladder, StepErrors, StepGrid, flag, num, p2, p3, toCsv, useRun, type Column } from './RunParts';
import type { ConvoCall, ConvoLine, ConvoSettings, ConvoSnapshot, ConvoStepSnapshot, EnvInfo, Settings } from '../types';

const FINISH_S = 60; // each step also waits for its last lines: the same as convoFinishS in backend/convo.go
const SHOWN = 100;

const calls = (n: number) => `${n} ${n === 1 ? 'call' : 'calls'}`;

function answer(s: ConvoSnapshot): string {
  if (s.passed && s.failedAt) return `Holds ${calls(s.passed)} with LLMs talking. Falls behind at ${s.failedAt}.`;
  if (s.passed) return `Holds at least ${calls(s.passed)} with LLMs talking${s.status === 'done' ? ' (no tested step failed)' : ' so far'}.`;
  if (s.failedAt) return `Doesn't keep up at ${calls(s.failedAt)}, the lowest step tested.`;
  return s.status === 'running' ? 'Measuring the first step…' : 'No result.';
}

const COLUMNS: Column<ConvoStepSnapshot>[] = [
  { head: 'Lines', cell: s => s.turns, title: 'Lines spoken and heard' },
  { head: 'Good', cell: s => share(s.good, s.turns), tone: () => 'strong', title: 'Started within the wait limit, with the words heard in time' },
  { head: 'Wait p50/95/99', cell: s => p3(s.waitMs), tone: () => 'mono-cell', title: 'In ms, from one side stopping to the other starting to speak' },
  { head: 'STT p50/95', cell: s => p2(s.sttMs), tone: () => 'mono-cell', title: 'In ms, from asking for the words to getting them' },
  { head: 'LLM first word', cell: s => num(s.llmFirstMs.p50), title: 'In ms, the middle line: asking the LLM to its first word' },
  { head: 'LLM whole p50/95', cell: s => p2(s.llmMs), tone: () => 'mono-cell', title: 'In ms, asking the LLM to its whole line' },
  { head: 'Voice p50/95', cell: s => p2(s.ttsMs), tone: () => 'mono-cell', title: 'In ms, asking the voice to having the line\'s audio' },
  { head: 'Words right', cell: s => (s.wordErrPct == null ? '—' : `${(100 - s.wordErrPct).toFixed(1).replace(/\.0$/, '')}%`), tone: () => 'strong' },
  { head: 'No final', cell: s => s.noFinal, tone: s => flag(s.noFinal, 'c-err'), title: 'No final words within 1.5 s: the other side got the partial words' },
  { head: 'Failed', cell: s => s.failed, tone: s => flag(s.failed, 'c-err'), title: 'Lines that failed: the call ended there' },
  { head: 'Goodbyes', cell: s => (s.callsEnded ? `${s.goodbyes} of ${s.callsEnded}` : '—'), title: 'Finished calls that ended with a goodbye, not the line limit' },
];

const ORDER: Record<ConvoLine['result'], number> = { failed: 0, 'no final': 1, slow: 2, good: 3 };
const RESULT_TEXT: Record<ConvoLine['result'], string> = { failed: 'Failed', 'no final': 'No final words', slow: 'Waited too long', good: 'Words wrong' };
const CSV_COLUMNS: (keyof ConvoLine)[] = ['at', 'calls', 'call', 'line', 'speaker', 'result', 'problem', 'waitMs', 'sttMs', 'llmFirstMs', 'llmMs', 'ttsMs', 'wordErrors', 'words', 'said', 'heard'];
const VOICES = CHATTERBOX_VOICES.map(v => ({ value: v, label: v }));

/** One call, line by line: what each side said, and what the other side heard. */
function Transcript({ call }: { call: ConvoCall }) {
  return (
    <div className="transcript">
      {call.lines.map(l => (
        <div key={l.line} className={`transcript-line is-${l.speaker}`}>
          <span className="transcript-who">{l.speaker === 'agent' ? 'Agent' : 'Caller'}</span>
          <div className="transcript-body">
            <p>{l.said || <span className="muted">(nothing)</span>}</p>
            {l.result !== 'failed' && l.heard !== l.said && (
              <p className="transcript-heard"><span className="muted">Heard as:</span> {l.heard || '(nothing)'}</p>
            )}
            {l.problem && <p className="c-err">{l.problem}</p>}
          </div>
          <span className={`mono transcript-ms ${l.result === 'good' ? 'muted' : 'c-warn'}`}
            title="Waited for this line, in ms: the other side stopping to this line starting">
            {l.waitMs != null ? `${l.waitMs} ms` : ''}
          </span>
        </div>
      ))}
      <div className="card-foot">Ended: {call.ending}</div>
    </div>
  );
}

export function ConvoTab({ active, settings, setSettings, env, openSetup, openStt }: {
  active: boolean;
  settings: Settings;
  setSettings: (fn: (s: Settings) => Settings) => void;
  env: EnvInfo;
  openSetup: (llmId: string) => void;
  openStt: () => void;
}) {
  const toast = useToast();
  const confirm = useConfirm();
  const { snap, lost, start, stop } = useRun<ConvoSnapshot>('llmcall');
  const [lines, setLines] = useState<ConvoLine[]>([]);
  const [kept, setKept] = useState<ConvoCall[]>([]);
  const [showLines, setShowLines] = useState(false);
  const [callNo, setCallNo] = useState('');
  const o = settings.convo;
  const update = (patch: Partial<ConvoSettings>) => setSettings(s => ({ ...s, convo: { ...s.convo, ...patch } }));
  const agent = llmById(settings, o.agentLlm);
  const caller = llmById(settings, o.callerLlm);

  const finishedRun = snap && !snap.running ? snap.finishedAt : null;
  useEffect(() => {
    setLines([]);
    setKept([]);
    setShowLines(false);
    if (!finishedRun) return;
    let current = true;
    fetch('/api/llmcall/lines')
      .then(r => { if (!r.ok) throw new Error(`HTTP ${r.status}`); return r.json(); })
      .then((d: { lines: ConvoLine[]; calls: ConvoCall[] }) => {
        if (!current) return;
        setLines(d.lines);
        setKept(d.calls);
        setCallNo(d.calls.length ? String(d.calls[0].call) : '');
      })
      .catch(e => { if (current) toast(`Could not load the calls (${(e as Error).message}). They are also in the saved report.`, 'error'); });
    return () => { current = false; };
  }, [finishedRun, toast]);

  const steps = parseSteps(o.steps);
  const planOk = validSteps(steps) && steps.every(n => n <= 500);
  const planSeconds = steps.length * (Number(o.ramp) + Number(o.hold) + FINISH_S);
  const stt = settings.stt;
  const sttAddress = stt.url.trim() || env.stt?.url || '';
  const sttModel = stt.model.trim() || env.stt?.model || 'nemotron-en';

  async function begin() {
    for (const l of [agent, caller]) {
      if (!l || !l.url.trim() || !l.model.trim()) {
        openSetup(l?.id ?? '');
        return toast('Enter the LLM\'s address and model here first.', 'error');
      }
    }
    if (!sttAddress) {
      openStt();
      return toast('Enter the address of your own STT here first.', 'error');
    }
    if (!o.agentScript.trim() || !o.callerScript.trim()) return toast('Both sides need a script.', 'error');
    if (!planOk) return toast('Enter whole numbers of calls from 1 to 500, such as 1, 5, 10.', 'error');
    const ok = await confirm({
      title: 'Start the LLM call simulation?',
      plan: [{ name: `${agent!.name} ↔ ${caller!.name}`, detail: steps.join(' → ') }],
      totals: [{ label: 'Takes up to', value: fmtDuration(planSeconds) }],
      description: (
        <>
          <span>
            Each call is two LLMs talking, up to {o.maxLines} lines. Every line is spoken by Chatterbox, heard by your own STT, and
            what was heard goes to the other LLM.
          </span>
          <span>Your STT key must allow at least <b>{steps[steps.length - 1]} sessions at once</b>.</span>
        </>
      ),
      warning: 'Run it when no real calls are using these servers.',
      confirmLabel: 'Start simulation',
      confirmIcon: Play,
    });
    if (!ok) return;
    const err = await start({
      agent: { llm: llmTarget(agent!), script: o.agentScript, voice: o.agentVoice },
      caller: { llm: llmTarget(caller!), script: o.callerScript, voice: o.callerVoice },
      voice: { provider: 'chatterbox', config: providerConfig('chatterbox', settings.providers.chatterbox) },
      stt: { url: stt.url.trim(), apiKey: stt.apiKey.trim(), model: stt.model.trim(), rate: Number(stt.rate), insecure: stt.insecure },
      steps,
      options: {
        maxLines: Number(o.maxLines), maxTokens: Number(o.maxTokens), maxWaitMs: Number(o.maxWait), goodPct: Number(o.good),
        maxWerPct: Number(o.maxWer), commitMs: Number(stt.commitMs), rampS: Number(o.ramp), holdS: Number(o.hold), stopOnFail: o.stopOnFail,
      },
    });
    if (err) toast(err, 'error');
    else toast('LLM call simulation started', 'success');
  }

  type NumberKey = 'maxLines' | 'maxTokens' | 'maxWait' | 'good' | 'maxWer' | 'ramp' | 'hold';
  const box = (key: NumberKey, label: string, min: number, max: number) => (
    <input type="number" aria-label={label} min={min} max={max} value={o[key]} onChange={e => update({ [key]: e.target.value })} />
  );
  const side = (who: 'agent' | 'caller') => {
    const isAgent = who === 'agent';
    const script = isAgent ? o.agentScript : o.callerScript;
    return (
      <div className="convo-side" id={`f-convo-${who}`}>
        <div className="overline">{isAgent ? 'Agent · starts the call' : 'Caller · answers the phone'}</div>
        <LlmPicker id={`f-convo-${who}-llm`} settings={settings} value={isAgent ? o.agentLlm : o.callerLlm}
          onChange={v => update(isAgent ? { agentLlm: v } : { callerLlm: v })} openSetup={openSetup} label={`${isAgent ? 'Agent' : 'Caller'} LLM`} />
        <Field id={`f-convo-${who}-voice`} label="Voice">
          <SelectField className="select-mono" value={isAgent ? o.agentVoice : o.callerVoice} ariaLabel={`${isAgent ? 'Agent' : 'Caller'} voice`}
            options={VOICES} onValueChange={v => update(isAgent ? { agentVoice: v } : { callerVoice: v })} />
        </Field>
        <Field id={`f-convo-${who}-script`} label="Script"
          action={(
            <button type="button" className="btn-link btn-link-sm"
              onClick={() => update(isAgent ? { agentScript: AGENT_SCRIPT } : { callerScript: CALLER_SCRIPT })}>Example</button>
          )}
          hint="Who they are and what they want. Rules for speaking on a phone call are added for you.">
          <textarea className="input script-input" rows={6} aria-label={`${isAgent ? 'Agent' : 'Caller'} script`} value={script}
            onChange={e => update(isAgent ? { agentScript: e.target.value } : { callerScript: e.target.value })} />
        </Field>
      </div>
    );
  };

  const shown = snap && snap.steps.length ? snap : null;
  const sortedLines = [...lines].sort((a, b) => ORDER[a.result] - ORDER[b.result]);
  const call = kept.find(c => String(c.call) === callNo);

  return (
    <>
      <HeaderActions show={active}>
        <button type="button" className="btn" disabled={!shown}
          onClick={() => download(`llm-call-simulation-${stamp()}.json`, JSON.stringify({ ...snap, linesToCheck: lines, calls: kept }, null, 2), 'application/json')}>
          <Download size={14} />Export JSON
        </button>
      </HeaderActions>

      <div className="sim-top">
        <section className="card sim-settings">
          <div className="convo-sides">{side('agent')}{side('caller')}</div>
          <div className="stt-using">
            <span className="muted">Heard by Own STT</span>
            <span className={`mono stt-using-host ${sttAddress ? '' : 'c-warn'}`}>{sttAddress ? hostOf(sttAddress) : 'no address yet'}</span>
            <span className="mono muted">{sttModel} · spoken by Chatterbox</span>
            <button type="button" className="btn-link btn-link-sm" onClick={openStt}><SlidersHorizontal size={13} />Change in Providers</button>
          </div>
          <div className="sim-providers">
            <div className="overline">Steps · calls at once</div>
            <div id="f-convo-steps" className="sim-provider">
              <StepsInput value={o.steps} disabled={false} label="Add a step: calls at once" onChange={v => update({ steps: v })} />
            </div>
          </div>
          <div className="sim-groups">
            <div className="sim-group">
              <div className="overline">Calls</div>
              <Field id="f-convo-lines" label="Lines per call" hint="Both sides together, unless they say goodbye.">
                <UnitBox small unit="lines">{box('maxLines', 'Lines per call', 2, 60)}</UnitBox>
              </Field>
              <Field id="f-convo-tokens" label="Longest line" hint="max_tokens for each line.">
                <UnitBox small unit="tokens">{box('maxTokens', 'Longest line in tokens', 16, 2048)}</UnitBox>
              </Field>
            </div>
            <div className="sim-group">
              <div className="overline">Pass criteria</div>
              <Field id="f-convo-wait" label="Longest acceptable wait" hint="One side stops → the other starts.">
                <UnitBox small unit="ms">{box('maxWait', 'Longest acceptable wait in milliseconds', 200, 30000)}</UnitBox>
              </Field>
              <Field id="f-convo-good" label="Good lines needed">
                <UnitBox small unit="%">{box('good', 'Good lines needed percent', 50, 100)}</UnitBox>
              </Field>
              <Field id="f-convo-wer" label="Most words wrong" hint="Heard differently from said.">
                <UnitBox small unit="%">{box('maxWer', 'Most words wrong percent', 1, 100)}</UnitBox>
              </Field>
            </div>
            <div className="sim-group">
              <div className="overline">Timing per step</div>
              <Field id="f-convo-ramp" label="Ramp-up" hint="New calls start gradually.">
                <UnitBox small unit="sec">{box('ramp', 'Ramp-up seconds', 0, 600)}</UnitBox>
              </Field>
              <Field id="f-convo-hold" label="Measuring time" hint="Use 300+ for a final check.">
                <UnitBox small unit="sec">{box('hold', 'Measuring time in seconds', 30, 3600)}</UnitBox>
              </Field>
            </div>
          </div>
          <div className="sim-options">
            <span>
              <CheckboxField checked={o.stopOnFail} onCheckedChange={v => update({ stopOnFail: v })}>Stop at the first failing step</CheckboxField>
            </span>
          </div>
        </section>

        <aside className="card sim-run">
          <div className="sim-run-head">This run</div>
          {snap?.running && !snap.stopping && !lost && snap.timeLeft && (
            <TimeLeft left={snap.timeLeft} steps={snap.steps.map(s => ({ calls: s.calls, status: s.status }))} />
          )}
          <div className="sim-plan">
            <div><span>Takes up to</span><b>{planOk ? fmtDuration(planSeconds) : '—'}</b></div>
            <div><span>Peak calls at once</span><b>{planOk ? steps[steps.length - 1] : '—'}</b></div>
            <div><span>LLM answers at the peak</span><b>{planOk ? `~ ${steps[steps.length - 1]} at once` : '—'}</b></div>
          </div>
          <div className="sim-warning"><TriangleAlert size={14} /><span>Run when no real calls are using these servers.</span></div>
          <div className="sim-actions">
            <span role="status">
              {lost ? <Ledger tone="err" title="Restart the Go server and refresh.">Server not responding</Ledger>
                : snap?.running ? <Ledger tone="run">{snap.stopping ? 'Hanging up' : `Running · ${calls(snap.openNow)} open`}</Ledger> : null}
            </span>
            {snap?.running ? (
              <button type="button" className="btn btn-lg btn-stop" disabled={snap.stopping}
                onClick={async () => { if (!(await stop())) toast('Could not reach the server to stop the simulation.', 'error'); }}>
                <Square size={12} />Stop
              </button>
            ) : (
              <button type="button" id="f-convo-start" className="btn btn-lg btn-primary" onClick={begin}><Play size={14} />Start simulation</button>
            )}
          </div>
        </aside>
      </div>

      {shown && (
        <section className="card">
          <div className="sim-result">
            <span className="overline" title={shown.report ? `Report saved to outputs/${shown.report}` : undefined}>
              {shown.agent.name} ({shown.agent.model}) ↔ {shown.caller.name} ({shown.caller.model}) · {shown.voiceName} · {shown.stt.host}{' '}
              · {shown.status === 'done' && finishedRun ? `finished ${finishedRun.slice(11)}` : shown.status}
            </span>
            <div className="sim-answer">{answer(shown)}</div>
            {shown.summary.length > 0 && <div className="stt-summary">{shown.summary.map((line, k) => <p key={k}>{line}</p>)}</div>}
            <Ladder items={shown.steps.map(s => ({ n: s.calls, status: s.status, note: s.turns ? `${share(s.good, s.turns)} good` : s.status === 'skipped' ? 'not run' : '—' }))} />
            {shown.steps.filter(s => s.reasons.length).map(s => (
              <div className="why" key={s.calls}>
                <b>Why {s.calls} failed</b>
                {s.reasons.map(r => <span key={r}>{r}</span>)}
              </div>
            ))}
          </div>
          <StepGrid steps={shown.steps} n={s => s.calls} head="Calls" columns={COLUMNS} ran={s => s.turns > 0} minWidth={1750} />
          <StepErrors steps={shown.steps.map(s => ({ n: s.calls, errors: s.errors, unit: s.calls === 1 ? 'call' : 'calls' }))} />

          {finishedRun && kept.length > 0 && (
            <div className="convo-read">
              <div className="convo-read-head">
                <span className="card-title">Read a call</span>
                <SelectField className="select-mono" value={callNo} ariaLabel="Call to read" onValueChange={setCallNo}
                  options={kept.map(c => ({ value: String(c.call), label: `Call ${c.call} · ${calls(c.calls)} at once · ${c.lines.length} lines · ${c.ending}` }))} />
                <span className="foot-hint">{kept.length} kept{shown.callsKept >= 300 ? ' (the first 300)' : ''}.</span>
              </div>
              {call && <Transcript call={call} />}
            </div>
          )}

          {finishedRun && (
            <div className="sim-foot">
              {lines.length > 0 ? (
                <>
                  <button type="button" className="problems-btn" aria-expanded={showLines} onClick={() => setShowLines(v => !v)}>
                    {lines.length} {lines.length === 1 ? 'line' : 'lines'} to check
                  </button>
                  <span className="foot-hint">Failed, late, or heard wrong. Times are UTC to match server logs.</span>
                </>
              ) : <span className="problems-none">Every line was on time and heard right</span>}
              <span className="grow" />
              {lines.length > 0 && (
                <button type="button" className="btn btn-sm" onClick={() => download(`llm-call-lines-${stamp()}.csv`, toCsv(lines, CSV_COLUMNS), 'text/csv;charset=utf-8')}>
                  <Download size={13} />Lines CSV
                </button>
              )}
            </div>
          )}
          {showLines && (
            <>
              <div className="scroll-x lines-table">
                <table>
                  <thead><tr>{['Started (UTC)', 'Calls', 'Who', 'Problem', 'Wait ms', 'STT ms', 'LLM ms', 'Voice ms', 'Said', 'Heard'].map(h => <th key={h}>{h}</th>)}</tr></thead>
                  <tbody>
                    {sortedLines.slice(0, SHOWN).map((l, i) => (
                      <tr key={i}>
                        <td>{l.at.replace('T', ' ').replace('Z', '')}</td>
                        <td>{l.calls}</td>
                        <td>{l.speaker}</td>
                        <td className={`stt-problem ${l.result === 'good' || l.result === 'slow' ? 'c-warn' : 'c-err'}`}>
                          {l.problem || RESULT_TEXT[l.result]}{l.wordErrors > 0 && l.result !== 'good' ? ` · ${l.wordErrors} words wrong` : ''}
                        </td>
                        <td className="strong">{num(l.waitMs)}</td>
                        <td>{num(l.sttMs)}</td>
                        <td>{num(l.llmMs)}</td>
                        <td>{num(l.ttsMs)}</td>
                        <td className="stt-said">{l.said}</td>
                        <td className="stt-said">{l.heard || '(nothing)'}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              {lines.length > SHOWN && <div className="card-foot">Showing the first {SHOWN}. The CSV has all {lines.length}.</div>}
            </>
          )}
        </section>
      )}
      {!shown && (
        <EmptyState icon={MessagesSquare} title="No LLM call simulation yet">
          Start one to hear two LLMs hold real calls through your voice and speech-to-text, and to find how many such calls the servers carry at once.
        </EmptyState>
      )}
    </>
  );
}
