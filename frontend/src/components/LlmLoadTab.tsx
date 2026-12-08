import { useEffect, useState } from 'react';
import { BrainCircuit, Download, Play, Square, TriangleAlert } from 'lucide-react';
import { download, fmtDuration, stamp } from '../api';
import { CheckboxField, EmptyState, Field, HeaderActions, Ledger, UnitBox, useConfirm, useToast } from '../ui';
import { StepsInput, TimeLeft, parseSteps, share, validSteps } from './CallSimTab';
import { LlmPicker, llmById, llmTarget } from './LlmSetup';
import { Ladder, StepErrors, StepGrid, flag, num, p2, p3, toCsv, useRun, type Column } from './RunParts';
import type { LlmLoadSettings, LlmLoadSnapshot, LlmRequestRow, LlmStepSnapshot, Settings } from '../types';

const FINISH_S = 30; // each step also waits for its last answers: the same as llmFinishS in backend/llmload.go
const SHOWN = 100;

const people = (n: number) => `${n} ${n === 1 ? 'person' : 'people'}`;

function answer(s: LlmLoadSnapshot): string {
  if (s.passed && s.failedAt) return `Keeps up with ${people(s.passed)} asking at once. Falls behind at ${s.failedAt}.`;
  if (s.passed) return `Keeps up with at least ${people(s.passed)} asking at once${s.status === 'done' ? ' (no tested step failed)' : ' so far'}.`;
  if (s.failedAt) return `Doesn't keep up with ${people(s.failedAt)}, the lowest step tested.`;
  return s.status === 'running' ? 'Measuring the first step…' : 'No result.';
}

const COLUMNS: Column<LlmStepSnapshot>[] = [
  { head: 'Questions', cell: s => s.requests, title: 'Questions measured' },
  { head: 'Good', cell: s => share(s.good, s.requests), tone: () => 'strong', title: 'The first word came within the limit' },
  { head: 'First word p50/95/99', cell: s => p3(s.firstMs), tone: () => 'mono-cell', title: 'In ms, from asking to the first word of the answer' },
  { head: 'Whole answer p50/95', cell: s => p2(s.totalMs), tone: () => 'mono-cell', title: 'In ms, from asking to the last word' },
  { head: 'Tokens/s each', cell: s => (s.speedP50 == null ? '—' : `${s.speedP50} (${s.speedLow})`), tone: () => 'mono-cell', title: 'How fast one person\'s answer was written: the middle answer, and the slowest 1 in 10 in brackets' },
  { head: 'Tokens/s total', cell: s => num(s.tokensPerS), title: 'Everyone together, while measuring' },
  { head: 'Answers/s', cell: s => num(s.answersPerS), title: 'Answers finished a second, while measuring' },
  { head: 'Tokens in / out', cell: s => (s.avgIn == null ? '—' : `${s.avgIn} / ${s.avgOut}`), tone: () => 'mono-cell', title: 'Average per question' },
  { head: 'Cut off', cell: s => s.cut, tone: s => flag(s.cut, 'c-warn'), title: 'Answers that stopped at the token limit' },
  { head: 'Empty', cell: s => s.empty, tone: s => flag(s.empty, 'c-warn') },
  { head: 'Failed', cell: s => s.failed, tone: s => flag(s.failed, 'c-err') },
];

const RESULT_TEXT: Record<LlmRequestRow['result'], string> = { failed: 'Failed', empty: 'Empty answer', slow: 'Slow first word', good: 'Good' };
const CSV_COLUMNS: (keyof LlmRequestRow)[] = ['at', 'users', 'user', 'result', 'problem', 'firstMs', 'totalMs', 'tokensIn', 'tokensOut', 'tokPerS', 'cut', 'thought', 'prompt', 'answer'];

export function LlmLoadTab({ active, settings, setSettings, prompts, openSetup }: {
  active: boolean;
  settings: Settings;
  setSettings: (fn: (s: Settings) => Settings) => void;
  prompts: string[];
  openSetup: (llmId: string) => void;
}) {
  const toast = useToast();
  const confirm = useConfirm();
  const { snap, lost, start, stop } = useRun<LlmLoadSnapshot>('llmload');
  const [rows, setRows] = useState<LlmRequestRow[]>([]);
  const [showRows, setShowRows] = useState(false);
  const o = settings.llmLoad;
  const update = (patch: Partial<LlmLoadSettings>) => setSettings(s => ({ ...s, llmLoad: { ...s.llmLoad, ...patch } }));
  const llm = llmById(settings, o.llm);

  const finishedRun = snap && !snap.running ? snap.finishedAt : null;
  useEffect(() => {
    setRows([]);
    setShowRows(false);
    if (!finishedRun) return;
    let current = true;
    fetch('/api/llmload/worst')
      .then(r => { if (!r.ok) throw new Error(`HTTP ${r.status}`); return r.json(); })
      .then((d: { requests: LlmRequestRow[] }) => { if (current) setRows(d.requests); })
      .catch(e => { if (current) toast(`Could not load the answers to check (${(e as Error).message}). They are also in the saved report.`, 'error'); });
    return () => { current = false; };
  }, [finishedRun, toast]);

  const steps = parseSteps(o.steps);
  const planOk = validSteps(steps) && steps.every(n => n <= 1000);
  const planSeconds = steps.length * (Number(o.ramp) + Number(o.hold) + FINISH_S);

  async function begin() {
    if (!llm || !llm.url.trim()) {
      openSetup(llm?.id ?? '');
      return toast('Enter the LLM\'s address here first.', 'error');
    }
    if (!llm.model.trim()) {
      openSetup(llm.id);
      return toast('Enter the model name here first, or test the connection to pick it.', 'error');
    }
    if (!planOk) return toast('Enter whole numbers of people from 1 to 1000, such as 1, 5, 10, 25.', 'error');
    if (prompts.length < 5) return toast('test_cases.json has no llmPrompts. Add at least 5.', 'error');
    const ok = await confirm({
      title: 'Start the LLM load test?',
      plan: [{ name: llm.name || 'LLM', detail: steps.join(' → ') }],
      totals: [{ label: 'Takes up to', value: fmtDuration(planSeconds) }],
      description: (
        <span>
          Up to <b>{steps[steps.length - 1]} people</b> ask {llm.model.trim()} questions back to back, each a fresh question from the{' '}
          {prompts.length} in <code>test_cases.json</code>, with answers up to {o.maxTokens} tokens. A paid LLM bills every answer.
        </span>
      ),
      warning: 'Run it when nobody else is using this LLM.',
      confirmLabel: 'Start test',
      confirmIcon: Play,
    });
    if (!ok) return;
    const err = await start({
      llm: llmTarget(llm),
      prompts,
      steps,
      options: {
        maxTokens: Number(o.maxTokens), temperature: Number(o.temperature), maxFirstMs: Number(o.maxFirst), goodPct: Number(o.good),
        system: o.system, rampS: Number(o.ramp), holdS: Number(o.hold), stopOnFail: o.stopOnFail,
      },
    });
    if (err) toast(err, 'error');
    else toast('LLM load test started', 'success');
  }

  type NumberKey = 'maxTokens' | 'temperature' | 'maxFirst' | 'good' | 'ramp' | 'hold';
  const box = (key: NumberKey, label: string, min: number, max: number, step = 1) => (
    <input type="number" aria-label={label} min={min} max={max} step={step} value={o[key]} onChange={e => update({ [key]: e.target.value })} />
  );
  const shown = snap && snap.steps.length ? snap : null;

  return (
    <>
      <HeaderActions show={active}>
        <button type="button" className="btn" disabled={!shown}
          onClick={() => download(`llm-load-test-${stamp()}.json`, JSON.stringify({ ...snap, answersToCheck: rows }, null, 2), 'application/json')}>
          <Download size={14} />Export JSON
        </button>
      </HeaderActions>

      <div className="sim-top">
        <section className="card sim-settings">
          <div className="sim-providers">
            <div className="overline">LLM &amp; steps · people asking at once</div>
            <LlmPicker id="f-llmload-llm" settings={settings} value={o.llm} onChange={v => update({ llm: v })} openSetup={openSetup} label="LLM to test" />
            <div id="f-llmload-steps" className="sim-provider">
              <StepsInput value={o.steps} disabled={false} label="Add a step: people asking at once" onChange={v => update({ steps: v })} />
            </div>
          </div>
          <div className="sim-groups">
            <div className="sim-group">
              <div className="overline">Questions</div>
              <Field id="f-llmload-tokens" label="Longest answer" hint="max_tokens on each question.">
                <UnitBox small unit="tokens">{box('maxTokens', 'Longest answer in tokens', 1, 8192)}</UnitBox>
              </Field>
              <Field id="f-llmload-temp" label="Temperature" hint="0 is the same answer every time.">
                <UnitBox small unit="0–2">{box('temperature', 'Temperature', 0, 2, 0.1)}</UnitBox>
              </Field>
            </div>
            <div className="sim-group">
              <div className="overline">Pass criteria</div>
              <Field id="f-llmload-first" label="First word within" hint="Asking → the first word.">
                <UnitBox small unit="ms">{box('maxFirst', 'First word within, milliseconds', 50, 60000)}</UnitBox>
              </Field>
              <Field id="f-llmload-good" label="Good answers needed" hint="First word in time.">
                <UnitBox small unit="%">{box('good', 'Good answers needed, percent', 50, 100)}</UnitBox>
              </Field>
            </div>
            <div className="sim-group">
              <div className="overline">Timing per step</div>
              <Field id="f-llmload-ramp" label="Ramp-up" hint="People join gradually.">
                <UnitBox small unit="sec">{box('ramp', 'Ramp-up seconds', 0, 600)}</UnitBox>
              </Field>
              <Field id="f-llmload-hold" label="Measuring time" hint="Use 300+ for a final check.">
                <UnitBox small unit="sec">{box('hold', 'Measuring time in seconds', 30, 3600)}</UnitBox>
              </Field>
            </div>
          </div>
          <div className="llm-system">
            <Field id="f-llmload-system" label="System prompt" hint="Sent before every question. Leave empty to send none.">
              <textarea className="input script-input" rows={2} aria-label="System prompt" value={o.system} onChange={e => update({ system: e.target.value })} />
            </Field>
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
            <TimeLeft left={snap.timeLeft} steps={snap.steps.map(s => ({ calls: s.users, status: s.status }))} unit={['person', 'people']} />
          )}
          <div className="sim-plan">
            <div><span>Takes up to</span><b>{planOk ? fmtDuration(planSeconds) : '—'}</b></div>
            <div><span>Most people at once</span><b>{planOk ? steps[steps.length - 1] : '—'}</b></div>
            <div><span>Questions to pick from</span><b>{prompts.length}</b></div>
          </div>
          <div className="sim-warning"><TriangleAlert size={14} /><span>Run when nobody else is using this LLM.</span></div>
          <div className="sim-actions">
            <span role="status">
              {lost ? <Ledger tone="err" title="Restart the Go server and refresh.">Server not responding</Ledger>
                : snap?.running ? <Ledger tone="run">{snap.stopping ? 'Stopping' : `Running · ${people(snap.openNow)} waiting`}</Ledger> : null}
            </span>
            {snap?.running ? (
              <button type="button" className="btn btn-lg btn-stop" disabled={snap.stopping}
                onClick={async () => { if (!(await stop())) toast('Could not reach the server to stop the test.', 'error'); }}>
                <Square size={12} />Stop
              </button>
            ) : (
              <button type="button" id="f-llmload-start" className="btn btn-lg btn-primary" onClick={begin}><Play size={14} />Start test</button>
            )}
          </div>
        </aside>
      </div>

      {shown && (
        <section className="card">
          <div className="sim-result">
            <span className="overline" title={shown.report ? `Report saved to outputs/${shown.report}` : undefined}>
              {shown.name} · {shown.model} · {shown.host} · {shown.status === 'done' && finishedRun ? `finished ${finishedRun.slice(11)}` : shown.status}
            </span>
            <div className="sim-answer">{answer(shown)}</div>
            {shown.summary.length > 0 && <div className="stt-summary">{shown.summary.map((line, k) => <p key={k}>{line}</p>)}</div>}
            <Ladder items={shown.steps.map(s => ({ n: s.users, status: s.status, note: s.requests ? `${share(s.good, s.requests)} good` : s.status === 'skipped' ? 'not run' : '—' }))} />
            {shown.steps.filter(s => s.reasons.length).map(s => (
              <div className="why" key={s.users}>
                <b>Why {s.users} failed</b>
                {s.reasons.map(r => <span key={r}>{r}</span>)}
              </div>
            ))}
          </div>
          <StepGrid steps={shown.steps} n={s => s.users} head="People" columns={COLUMNS} ran={s => s.requests > 0} minWidth={1750} />
          <StepErrors steps={shown.steps.map(s => ({ n: s.users, errors: s.errors, unit: s.users === 1 ? 'person' : 'people' }))} />
          {finishedRun && (
            <div className="sim-foot">
              {rows.length > 0 ? (
                <>
                  <button type="button" className="problems-btn" aria-expanded={showRows} onClick={() => setShowRows(v => !v)}>
                    Slowest and failed answers
                  </button>
                  <span className="foot-hint">Worst first. Times are UTC to match server logs.</span>
                </>
              ) : <span className="problems-none">No answers were measured</span>}
              <span className="grow" />
              {rows.length > 0 && (
                <button type="button" className="btn btn-sm" onClick={() => download(`llm-answers-to-check-${stamp()}.csv`, toCsv(rows, CSV_COLUMNS), 'text/csv;charset=utf-8')}>
                  <Download size={13} />Worst CSV
                </button>
              )}
              {shown.requests > 0 && (
                <a className="btn btn-sm" href="/api/llmload/requests.csv" download={`llm-all-questions-${stamp()}.csv`}>
                  <Download size={13} />All {shown.requests} questions CSV
                </a>
              )}
            </div>
          )}
          {showRows && (
            <>
              <div className="scroll-x lines-table">
                <table>
                  <thead><tr>{['Asked (UTC)', 'People', 'Result', 'First word ms', 'Whole ms', 'Tokens out', 'Tokens/s', 'Question', 'Answer'].map(h => <th key={h}>{h}</th>)}</tr></thead>
                  <tbody>
                    {rows.slice(0, SHOWN).map((r, i) => (
                      <tr key={i}>
                        <td>{r.at.replace('T', ' ').replace('Z', '')}</td>
                        <td>{r.users}</td>
                        <td className={`stt-problem ${r.result === 'good' ? '' : r.result === 'slow' || r.result === 'empty' ? 'c-warn' : 'c-err'}`}>
                          {r.problem || RESULT_TEXT[r.result]}{r.cut ? ' · cut off' : ''}
                        </td>
                        <td className="strong">{num(r.firstMs)}</td>
                        <td>{num(r.totalMs)}</td>
                        <td>{r.tokensOut}</td>
                        <td>{num(r.tokPerS)}</td>
                        <td className="stt-said">{r.prompt}</td>
                        <td className="stt-said">{r.answer || '(nothing)'}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              {rows.length > SHOWN && <div className="card-foot">Showing the first {SHOWN}. The CSVs have the rest.</div>}
            </>
          )}
        </section>
      )}
      {!shown && (
        <EmptyState icon={BrainCircuit} title="No LLM load test yet">
          Start one to find how many people your LLM can answer at once before the first word comes too late.
        </EmptyState>
      )}
    </>
  );
}
