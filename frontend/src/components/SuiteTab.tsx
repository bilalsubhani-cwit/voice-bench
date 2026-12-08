import { useMemo, useRef, useState } from 'react';
import { flushSync } from 'react-dom';
import { Dialog, DropdownMenu, ToggleGroup } from 'radix-ui';
import { ArrowUpRight, Check, ChevronDown, Download, Folder, ListChecks, Minus, Play, Plus, Search, Square, Trash2, TriangleAlert } from 'lucide-react';
import { audioUrl, download, fmtBytes, fmtMs, fmtMsShort, stamp, synthesize } from '../api';
import { PROVIDERS } from '../providers';
import { insertToken } from '../tags';
import { CheckboxField, EmptyState, Field, HeaderActions, Ledger, useConfirm, useToast } from '../ui';
import { PlayButton, TagPalette, TaggedText } from './common';
import type { ProviderId, Results, Settings, SynthResult, TestCase, Verdict } from '../types';

const ALL = '__all';
const MAX_PARALLEL = 8;

type JobState = 'queued' | 'generating';
type Jobs = Record<string, JobState>; // key: "<case id>|<provider>"
interface Progress { done: number; total: number; state: 'running' | 'stopping' | 'stopped' | 'finished' }

function ResultCell({ result, job, text, label, onPatch }: {
  result?: SynthResult; job?: JobState; text: string; label: string; onPatch: (patch: Partial<SynthResult>) => void;
}) {
  if (job === 'generating') return <Ledger tone="run" className="cell-state">Generating</Ledger>;
  if (job === 'queued') return <Ledger tone="dorm" className="cell-state">Queued</Ledger>;
  if (!result) return <span className="cell-none">Not run</span>;
  if (!result.ok) {
    return (
      <>
        <Ledger tone="err" className="cell-state">Failed</Ledger>
        {result.detail
          ? <details className="cell-error"><summary>{result.error}</summary><pre>{result.detail}</pre></details>
          : <div className="cell-error">{result.error}</div>}
      </>
    );
  }
  const url = audioUrl(result.file!);
  return (
    <>
      <div className="cell-row">
        <PlayButton small url={url} label={label} />
        <span className="mono cell-times"
          title={`Time to first audio / total time${result.sentText !== text ? `\nSent: ${result.sentText}` : ''}`}>
          {fmtMsShort(result.ttfb!)} <span className="faint">/</span> {fmtMsShort(result.total!)}
        </span>
        <span className="grow" />
        <a className="mono cell-size" href={url} download={result.file!.split('/').pop()} title="Download clip">{fmtBytes(result.bytes!)}</a>
      </div>
      <div className="cell-row cell-rate">
        <ToggleGroup.Root type="single" className="verdicts" aria-label={`Rating for ${label}`}
          value={result.verdict || ''} onValueChange={v => onPatch({ verdict: (v || '') as Verdict | '' })}>
          <ToggleGroup.Item value="pass" className="v-pass">Pass</ToggleGroup.Item>
          <ToggleGroup.Item value="partial" className="v-partial">Partial</ToggleGroup.Item>
          <ToggleGroup.Item value="fail" className="v-fail">Fail</ToggleGroup.Item>
        </ToggleGroup.Root>
        <input className="notes" placeholder="Notes" aria-label={`Notes for ${label}`} defaultValue={result.notes || ''}
          onBlur={e => { if (e.target.value !== (result.notes || '')) onPatch({ notes: e.target.value }); }} />
      </div>
      {result.warning && <div className="note note-warn"><TriangleAlert size={13} />{result.warning}</div>}
    </>
  );
}

export function SuiteTab({ active, settings, setSettings, tags, cases, customCases, setCustomCases, results, setResults, openInPlayground }: {
  active: boolean;
  settings: Settings;
  setSettings: (fn: (s: Settings) => Settings) => void;
  tags: Record<string, string[]>;
  cases: TestCase[];
  customCases: TestCase[];
  setCustomCases: (fn: (c: TestCase[]) => TestCase[]) => void;
  results: Results;
  setResults: (fn: (r: Results) => Results) => void;
  openInPlayground: (text: string) => void;
}) {
  const toast = useToast();
  const confirm = useConfirm();
  const [savedCategory, setCategory] = useState(ALL);
  const [search, setSearch] = useState('');
  const [deselected, setDeselected] = useState<Set<string>>(new Set()); // everything starts selected
  const [jobs, setJobs] = useState<Jobs>({});
  const [progress, setProgress] = useState<Progress | null>(null);
  const stopRef = useRef(false);
  const [adding, setAdding] = useState(false);
  const [newText, setNewText] = useState('');
  const [newCat, setNewCat] = useState('Custom');
  const newRef = useRef<HTMLTextAreaElement>(null);

  const running = progress?.state === 'running' || progress?.state === 'stopping';
  const categories = useMemo(() => {
    const counts = new Map<string, number>();
    for (const c of cases) counts.set(c.category, (counts.get(c.category) ?? 0) + 1);
    return [...counts];
  }, [cases]);
  // Deleting the last custom case can remove the category being shown.
  const category = categories.some(([name]) => name === savedCategory) ? savedCategory : ALL;
  const inCategory = cases.filter(c => category === ALL || c.category === category);
  const words = search.toLowerCase().split(/\s+/).filter(Boolean);
  const visible = inCategory.filter(c => {
    const hay = `${c.id} ${c.category} ${c.text}`.toLowerCase();
    return words.every(w => hay.includes(w));
  });
  const selectedVisible = visible.filter(c => !deselected.has(c.id));
  const allChecked = visible.length > 0 && selectedVisible.length === visible.length
    ? true : selectedVisible.length ? 'indeterminate' as const : false;

  const parallel = Math.min(MAX_PARALLEL, Math.max(1, parseInt(settings.suiteConcurrency, 10) || 2));
  const setParallel = (n: number) => setSettings(s => ({ ...s, suiteConcurrency: String(Math.min(MAX_PARALLEL, Math.max(1, n))) }));

  const toggle = (id: string, on: boolean) =>
    setDeselected(s => { const n = new Set(s); if (on) n.delete(id); else n.add(id); return n; });

  const patchResult = (caseId: string, p: ProviderId, patch: Partial<SynthResult>) =>
    setResults(r => {
      const current = r[caseId]?.[p];
      return current ? { ...r, [caseId]: { ...r[caseId], [p]: { ...current, ...patch } } } : r;
    });

  async function run() {
    const providers = PROVIDERS.filter(p => settings.providers[p.id].enabled).map(p => p.id);
    if (!providers.length) return toast('Enable at least one provider on the Providers page.');
    if (!selectedVisible.length) return toast('Select at least one test case.');
    const queue = selectedVisible.flatMap(c => providers.map(p => ({ c, p, key: `${c.id}|${p}` })));
    const total = queue.length;
    setJobs(Object.fromEntries(queue.map(j => [j.key, 'queued' as const])));
    stopRef.current = false;
    let done = 0;
    setProgress({ done, total, state: 'running' });
    const worker = async () => {
      while (queue.length && !stopRef.current) {
        const { c, p, key } = queue.shift()!;
        setJobs(j => ({ ...j, [key]: 'generating' }));
        const r = await synthesize(p, settings.providers[p], c.text, c.id);
        setResults(prev => ({ ...prev, [c.id]: { ...prev[c.id], [p]: r } }));
        setJobs(j => { const n = { ...j }; delete n[key]; return n; });
        done += 1;
        setProgress({ done, total, state: stopRef.current ? 'stopping' : 'running' });
      }
    };
    await Promise.all(Array.from({ length: parallel }, worker));
    setJobs({});
    setProgress({ done, total, state: done < total ? 'stopped' : 'finished' });
  }

  function stop() {
    stopRef.current = true;
    setJobs(j => Object.fromEntries(Object.entries(j).filter(([, state]) => state === 'generating')));
    setProgress(p => p && { ...p, state: 'stopping' });
  }

  function exportRows() {
    const rows: Record<string, string | number>[] = [];
    for (const c of cases) {
      for (const { id: p, name } of PROVIDERS) {
        const r = results[c.id]?.[p];
        if (!r) continue;
        rows.push({
          case_id: c.id, category: c.category, text: c.text, provider: name, model: r.model || '',
          sent_text: r.sentText || '', status: r.ok ? 'ok' : 'error', verdict: r.verdict || '', notes: r.notes || '',
          ttfb_ms: r.ok ? r.ttfb! : '', total_ms: r.ok ? r.total! : '', bytes: r.ok ? r.bytes! : '',
          file: r.ok ? `outputs/${r.file}` : '', error: r.ok ? '' : r.error || '', generated_at: r.at || '',
        });
      }
    }
    return rows;
  }

  function exportCsv() {
    const rows = exportRows();
    if (!rows.length) return toast('No results to export yet.');
    const cols = Object.keys(rows[0]);
    const esc = (v: unknown) => `"${String(v ?? '').replace(/"/g, '""')}"`;
    download(`tts-results-${stamp()}.csv`, `﻿${[cols.join(','), ...rows.map(r => cols.map(c => esc(r[c])).join(','))].join('\r\n')}`, 'text/csv;charset=utf-8');
  }

  function exportJson() {
    const rows = exportRows();
    if (!rows.length) return toast('No results to export yet.');
    download(`tts-results-${stamp()}.json`, JSON.stringify(rows, null, 2), 'application/json');
  }

  async function clearAll() {
    const ok = await confirm({
      title: 'Clear all results?', description: <span>Ratings and notes are removed. Audio files in outputs/ are kept.</span>,
      confirmLabel: 'Clear results', confirmIcon: Trash2, danger: true,
    });
    if (!ok) return;
    setResults(() => ({}));
    setProgress(null);
  }

  function addCase() {
    const text = newText.trim();
    if (!text) return toast('Write a test sentence first.');
    const id = `custom-${Date.now().toString(36)}`;
    setCustomCases(list => [...list, { id, category: newCat.trim() || 'Custom', text, custom: true }]);
    setNewText('');
    setAdding(false);
    toast(`Added ${id}`, 'success');
  }

  async function deleteCase(id: string) {
    const ok = await confirm({
      title: 'Delete this test case?', description: <span>The custom case and its results are removed.</span>,
      confirmLabel: 'Delete', confirmIcon: Trash2, danger: true,
    });
    if (!ok) return;
    setCustomCases(list => list.filter(c => c.id !== id));
    setResults(r => { const n = { ...r }; delete n[id]; return n; });
  }

  const summary = PROVIDERS.map(({ id, name }) => {
    const rs = cases.map(c => results[c.id]?.[id]).filter((r): r is SynthResult => !!r);
    const ok = rs.filter(r => r.ok);
    const count = (v: Verdict) => ok.filter(r => r.verdict === v).length;
    const avg = (xs: number[]) => (xs.length ? Math.round(xs.reduce((a, b) => a + b, 0) / xs.length) : 0);
    const pass = count('pass'), partial = count('partial'), fail = count('fail');
    return {
      id, name, ran: rs.length, ok: ok.length, errors: rs.length - ok.length, pass, partial, fail,
      unrated: ok.length - pass - partial - fail, ttfb: avg(ok.map(r => r.ttfb!)), total: avg(ok.map(r => r.total!)),
    };
  });
  const hasResults = summary.some(s => s.ran > 0);
  const progressText = progress && {
    running: '', stopping: 'Stopping · ', stopped: 'Stopped · ', finished: 'Finished · ',
  }[progress.state];

  return (
    <>
      <HeaderActions show={active}>
        <button type="button" id="f-suite-add" className="btn" onClick={() => setAdding(true)}><Plus size={14} />Add case</button>
        <div className="btn-pair" id="f-suite-export">
          <button type="button" title="Export results as CSV" onClick={exportCsv}><Download size={14} />CSV</button>
          <button type="button" title="Export results as JSON" onClick={exportJson}>JSON</button>
        </div>
      </HeaderActions>

      {hasResults && (
        <div className="cards-grid">
          {summary.map(s => (
            <div className="card summary-card" key={s.id}>
              <div className="summary-head">
                <span className="card-title">{s.name}</span>
                <span className="mono muted">{s.ok} / {cases.length} generated</span>
                {s.errors > 0 && <span className="mono c-err">{s.errors} failed</span>}
                <span className="grow" />
                <span className="mono muted">avg TTFB <b>{s.ok ? fmtMs(s.ttfb) : '—'}</b> · total <b>{s.ok ? fmtMs(s.total) : '—'}</b></span>
              </div>
              <div className="rating-bar">
                {([['ok', s.pass], ['warn', s.partial], ['err', s.fail]] as const).map(([tone, n]) => (
                  n > 0 && <span key={tone} className={`fill-${tone}`} style={{ width: `${(100 * n) / Math.max(1, cases.length)}%` }} />
                ))}
              </div>
              <div className="rating-legend">
                <span><i className="fill-ok" />Pass <b>{s.pass}</b></span>
                <span><i className="fill-warn" />Partial <b>{s.partial}</b></span>
                <span><i className="fill-err" />Fail <b>{s.fail}</b></span>
                <span className="muted"><i className="fill-none" />Unrated {s.unrated}</span>
              </div>
            </div>
          ))}
        </div>
      )}

      <section className="card" id="f-suite-table">
        <div className="suite-bar">
          <DropdownMenu.Root>
            <DropdownMenu.Trigger className="cat-btn" id="f-suite-filter" aria-label="Category">
              <Folder size={14} />
              <span className="grow ellipsis">{category === ALL ? 'All categories' : category}</span>
              <span className="count count-on">{inCategory.length}</span>
              <ChevronDown size={14} />
            </DropdownMenu.Trigger>
            <DropdownMenu.Portal>
              <DropdownMenu.Content className="menu cat-menu" align="start" sideOffset={6} collisionPadding={8}>
                <DropdownMenu.RadioGroup value={category} onValueChange={setCategory}>
                  {[[ALL, cases.length] as const, ...categories].map(([name, n]) => (
                    <DropdownMenu.RadioItem key={name} value={name} className="menu-item">
                      <span className="grow">{name === ALL ? 'All categories' : name}</span>
                      <span className="mono muted">{n}</span>
                      <span className="menu-check">
                        <DropdownMenu.ItemIndicator><Check size={13} /></DropdownMenu.ItemIndicator>
                      </span>
                    </DropdownMenu.RadioItem>
                  ))}
                </DropdownMenu.RadioGroup>
              </DropdownMenu.Content>
            </DropdownMenu.Portal>
          </DropdownMenu.Root>
          <label className="filter-box">
            <Search size={14} />
            <input id="f-suite-search" value={search} placeholder="Filter cases" aria-label="Filter cases" spellCheck={false}
              onChange={e => setSearch(e.target.value)} />
          </label>
          <span className="suite-parallel-label">Parallel</span>
          <div className="stepper" id="f-suite-concurrency" role="group" aria-label="Parallel requests">
            <button type="button" aria-label="Fewer parallel requests" disabled={parallel <= 1} onClick={() => setParallel(parallel - 1)}><Minus size={13} /></button>
            <span aria-live="polite">{parallel}</span>
            <button type="button" aria-label="More parallel requests" disabled={parallel >= MAX_PARALLEL} onClick={() => setParallel(parallel + 1)}><Plus size={13} /></button>
          </div>
          <span className="grow" />
          {progress && (
            <div className="suite-progress" role="status">
              <span className="mono">{progressText}{progress.done} / {progress.total}</span>
              <span className="meter"><span style={{ width: `${(100 * progress.done) / progress.total}%` }} /></span>
            </div>
          )}
          {running
            ? <button type="button" className="btn btn-sm btn-wide btn-stop" disabled={progress?.state === 'stopping'} onClick={stop}><Square size={12} />Stop</button>
            : <button type="button" id="f-suite-run" className="btn btn-sm btn-wide btn-primary" onClick={run}><Play size={12} />Run selected ({selectedVisible.length})</button>}
        </div>

        <div className="scroll-x">
          <div className="suite-table">
            <div className="table-head suite-row">
              <span className="suite-check">
                <CheckboxField ariaLabel="Select all shown cases" checked={allChecked}
                  onCheckedChange={on => setDeselected(s => {
                    const n = new Set(s);
                    visible.forEach(c => (on ? n.delete(c.id) : n.add(c.id)));
                    return n;
                  })} />
              </span>
              <span className="suite-th">Case · {selectedVisible.length} selected of {cases.length}</span>
              {PROVIDERS.map(p => <span key={p.id} className="suite-th suite-th-provider">{p.name}{settings.providers[p.id].enabled ? '' : ' · off'}</span>)}
            </div>
            {visible.map(c => (
              <div className="suite-row suite-case" key={c.id}>
                <span className="suite-check">
                  <CheckboxField ariaLabel={`Select ${c.id}`} checked={!deselected.has(c.id)} onCheckedChange={on => toggle(c.id, on)} />
                </span>
                <div className="case-cell">
                  <div className="case-meta">
                    <span className="mono">{c.id}</span>
                    <span className="case-cat">{c.category}</span>
                    <span className="grow" />
                    {c.custom && <button type="button" className="case-link case-delete" disabled={running} onClick={() => deleteCase(c.id)}><Trash2 size={12} />Delete</button>}
                    <button type="button" className="case-link" onClick={() => openInPlayground(c.text)}><ArrowUpRight size={12} />Playground</button>
                  </div>
                  <div className="case-text" title={c.text}><TaggedText text={c.text} /></div>
                </div>
                {PROVIDERS.map(({ id: p, name }) => (
                  <div key={p} className="result-cell">
                    <ResultCell result={results[c.id]?.[p]} job={jobs[`${c.id}|${p}`]} text={c.text} label={`${name}, ${c.id}`}
                      onPatch={patch => patchResult(c.id, p, patch)} />
                  </div>
                ))}
              </div>
            ))}
          </div>
        </div>
        {!visible.length && (
          <div className="suite-empty">
            <EmptyState icon={ListChecks} title="No matching cases">Change the category or clear the filter to see more.</EmptyState>
          </div>
        )}
        <div className="card-foot">
          <span>
            {visible.length ? `Rows 1–${visible.length} of ${inCategory.length}` : `0 of ${inCategory.length} rows`}
            {category === ALL ? '' : ' in this category'}
            {customCases.length > 0 && ` · ${customCases.length} custom saved in this browser`}
          </span>
          <span className="grow" />
          {hasResults && (
            <button type="button" className="btn-link btn-link-sm btn-quiet" disabled={running} onClick={clearAll}><Trash2 size={13} />Clear results</button>
          )}
        </div>
      </section>

      <Dialog.Root open={adding} onOpenChange={setAdding}>
        <Dialog.Portal>
          <Dialog.Overlay className="overlay" />
          <Dialog.Content className="dialog dialog-wide" aria-describedby={undefined}
            onOpenAutoFocus={e => { e.preventDefault(); newRef.current?.focus(); }}>
            <Dialog.Title className="dialog-title">Add a test case</Dialog.Title>
            <div className="add-editor">
              <TagPalette tags={tags} onInsert={token => {
                const el = newRef.current;
                const next = insertToken(newText, el?.selectionStart ?? newText.length, token);
                flushSync(() => setNewText(next.value));
                el?.focus();
                el?.setSelectionRange(next.caret, next.caret);
              }} />
              <textarea ref={newRef} className="editor-text" rows={3} value={newText} aria-label="Test sentence"
                onChange={e => setNewText(e.target.value)} placeholder="[[style: friendly]] Hi, this is Aria calling from City Clinic." />
            </div>
            <Field label="Category">
              <input className="input" aria-label="Category" value={newCat} onChange={e => setNewCat(e.target.value)} />
            </Field>
            <div className="dialog-actions">
              <Dialog.Close className="btn btn-md btn-wide">Cancel</Dialog.Close>
              <button type="button" className="btn btn-md btn-wide btn-primary" onClick={addCase}><Plus size={13} />Add case</button>
            </div>
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>
    </>
  );
}
