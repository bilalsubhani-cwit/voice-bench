import { useRef, useState } from 'react';
import { flushSync } from 'react-dom';
import { Popover } from 'radix-ui';
import { AudioLines, CircleAlert, Download, Info, Play, RotateCcw, Scissors, TextQuote, Trash2, TriangleAlert } from 'lucide-react';
import { audioUrl, fmtBytes, fmtClock, fmtMs, synthesize } from '../api';
import { WAVE_BARS, seek, useClip, usePlayer } from '../audio';
import { PROVIDERS, providerName } from '../providers';
import { insertToken, splitTags } from '../tags';
import { EmptyState, HeaderActions, Ledger, SelectField, useToast } from '../ui';
import { PlayButton, TagPalette, TaggedText } from './common';
import type { ProviderId, Settings, SynthResult, TestCase } from '../types';

interface Run {
  id: number;
  time: string;
  text: string;
  results: Partial<Record<ProviderId, SynthResult | null>>; // null = still generating
}

function Player({ result, name }: { result: SynthResult; name: string }) {
  const url = audioUrl(result.file!);
  const clip = useClip(url);
  const player = usePlayer(url);
  const duration = clip?.duration || player.duration;
  const played = duration ? player.time / duration : 0;
  const jump = (seconds: number) => { if (duration) seek(url, Math.min(Math.max(0, seconds), duration - 0.05)); };
  return (
    <div className="player">
      <PlayButton url={url} label={name} />
      <div className="wave" role="slider" tabIndex={0} aria-label={`${name} position`} aria-valuemin={0}
        aria-valuemax={Math.round(duration)} aria-valuenow={Math.round(player.time)}
        aria-valuetext={`${fmtClock(player.time)} of ${fmtClock(duration)}`}
        onClick={e => {
          const box = e.currentTarget.getBoundingClientRect();
          jump(((e.clientX - box.left) / box.width) * duration);
        }}
        onKeyDown={e => {
          if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return;
          e.preventDefault();
          jump(player.time + (e.key === 'ArrowRight' ? 1 : -1));
        }}>
        {Array.from({ length: WAVE_BARS }, (_, i) => (
          <span key={i} className={i / WAVE_BARS < played ? 'is-played' : ''}
            style={{ height: Math.max(3, Math.round((clip?.peaks[i] ?? 0) * 24)) }} />
        ))}
      </div>
      <span className="mono player-time">{fmtClock(player.time)} / {duration ? fmtClock(Math.max(1, Math.round(duration))) : '–:––'}</span>
      <a href={url} download={result.file!.split('/').pop()} className="icon-link" title="Download" aria-label={`Download ${name} clip`}><Download size={14} /></a>
    </div>
  );
}

function Stat({ label, value, delta }: { label: string; value: string; delta?: string }) {
  return (
    <div className="stat">
      <span className="overline">{label}</span>
      <span className="stat-value">{value}{delta && <span className="stat-delta">{delta}</span>}</span>
    </div>
  );
}

function ResultCell({ id, run, result, best, onRetry }: {
  id: ProviderId; run: Run; result: SynthResult | null | undefined; best: number | null; onRetry: () => void;
}) {
  const name = providerName(id);
  const fastest = best !== null && result?.ok && result.ttfb === best;
  return (
    <div className="run-cell">
      <div className="run-cell-head">
        <span className="card-title">{name}</span>
        {result?.model && <span className="mono muted ellipsis">{result.model}</span>}
        <span className="grow" />
        {!result && <Ledger tone="run">Generating</Ledger>}
        {fastest && <Ledger tone="ok">Fastest</Ledger>}
        {result && !result.ok && <Ledger tone="err">Failed</Ledger>}
      </div>
      {result?.ok && (
        <>
          <Player result={result} name={name} />
          <div className="stats">
            <Stat label="TTFB" value={fmtMs(result.ttfb!)} delta={best !== null && result.ttfb! > best ? `+${result.ttfb! - best}` : undefined} />
            <Stat label="Total" value={fmtMs(result.total!)} />
            <Stat label="Size" value={fmtBytes(result.bytes!)} />
          </div>
          {result.sentText !== run.text && (
            <div className="note" title={`Sent: ${result.sentText}`}>
              <Scissors size={13} />{splitTags(result.sentText).some(p => p.tag) ? 'Tags changed before sending' : 'Tags removed before sending'}
            </div>
          )}
          {result.warning && <div className="note note-warn"><TriangleAlert size={13} />{result.warning}</div>}
        </>
      )}
      {result && !result.ok && (
        <>
          <div className="error-box">
            <div className="error-title"><CircleAlert size={15} /><b>{result.error}</b></div>
            {result.detail && <pre>{result.detail}</pre>}
          </div>
          <button type="button" className="btn btn-sm btn-start" onClick={onRetry}><RotateCcw size={13} />Retry</button>
        </>
      )}
    </div>
  );
}

export function PlaygroundTab({ active, settings, tags, cases, text, setText }: {
  active: boolean;
  settings: Settings;
  tags: Record<string, string[]>;
  cases: TestCase[];
  text: string;
  setText: (t: string) => void;
}) {
  const toast = useToast();
  const ref = useRef<HTMLTextAreaElement>(null);
  const [runs, setRuns] = useState<Run[]>([]);
  const [busy, setBusy] = useState(false);
  const enabled = PROVIDERS.filter(p => settings.providers[p.id].enabled);

  function insert(token: string) {
    const el = ref.current;
    const next = insertToken(text, el?.selectionStart ?? text.length, token);
    flushSync(() => setText(next.value)); // render now so the caret can be placed before the next keystroke
    el?.focus();
    el?.setSelectionRange(next.caret, next.caret);
  }

  const setResult = (runId: number, p: ProviderId, r: SynthResult | null) =>
    setRuns(list => list.map(run => (run.id === runId ? { ...run, results: { ...run.results, [p]: r } } : run)));

  async function speak(runId: number, p: ProviderId, t: string) {
    setResult(runId, p, null);
    setResult(runId, p, await synthesize(p, settings.providers[p], t, 'playground'));
  }

  async function generate() {
    if (busy) return;
    const t = text.trim();
    if (!t) return toast('Type something for the agent to say first.');
    if (!enabled.length) return toast('Enable at least one provider on the Providers page.');
    setBusy(true);
    const id = Date.now();
    setRuns(r => [{
      id, time: new Date().toLocaleTimeString([], { hour12: false }), text: t,
      results: Object.fromEntries(enabled.map(p => [p.id, null])),
    }, ...r]);
    await Promise.all(enabled.map(p => speak(id, p.id, t)));
    setBusy(false);
  }

  const groups = Object.entries(cases.reduce<Record<string, TestCase[]>>((acc, c) => {
    (acc[c.category] ||= []).push(c);
    return acc;
  }, {})).map(([group, list]) => ({
    group,
    items: list.map(c => ({ value: c.id, label: c.text.length > 80 ? `${c.text.slice(0, 79)}…` : c.text })),
  }));

  return (
    <>
      <HeaderActions show={active}>
        <button type="button" className="btn" onClick={() => setRuns([])} disabled={!runs.length}><Trash2 size={14} />Clear results</button>
      </HeaderActions>

      <section className="card editor">
        <div id="f-pg-palette"><TagPalette tags={tags} onInsert={insert} /></div>
        <textarea ref={ref} id="f-pg-text" className="editor-text" rows={4} value={text} aria-label="Text to speak"
          onChange={e => setText(e.target.value)}
          onKeyDown={e => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); generate(); } }}
          placeholder="Type what the agent says, and click a tag above to insert it." />
        <div className="editor-foot">
          <div id="f-pg-sample">
            <SelectField className="select-sm select-sample" value="" placeholder="Load a sample sentence…" ariaLabel="Sample sentence"
              icon={TextQuote} options={groups}
              onValueChange={v => { const c = cases.find(x => x.id === v); if (c) setText(c.text); }} />
          </div>
          <span className="mono muted">{text.length} chars</span>
          <span className="editor-targets">→ {enabled.map(p => p.name).join(', ') || 'no provider enabled'}</span>
          <span className="grow" />
          <Popover.Root>
            <Popover.Trigger className="btn-link"><Info size={14} />Tag syntax</Popover.Trigger>
            <Popover.Portal>
              <Popover.Content className="menu syntax" align="end" sideOffset={6} collisionPadding={12}>
                <p><code>[[style: calm]]</code> applies from where it appears to the end of the text. Click two styles in a row to combine them.</p>
                <p><code>{'<break time="300ms"/>'}</code> is an exact pause. <code>[[speed: 0.9]]</code> changes the pace.</p>
                <p>Chatterbox Nano can also make sounds such as <code>[chuckle]</code>. Put them where they should happen.</p>
                <p>Deepgram doesn't understand tags. Set its emotion tags to <b>Remove all tags</b>.</p>
              </Popover.Content>
            </Popover.Portal>
          </Popover.Root>
          <button type="button" id="f-pg-generate" className="btn btn-md btn-primary btn-generate" onClick={generate} disabled={busy}>
            <Play size={14} />Generate<span className="kbd kbd-primary">⌘↵</span>
          </button>
        </div>
      </section>

      {runs.length > 0 ? (
        <>
          <div className="results-rule">
            <span className="overline">Results · {runs.length} {runs.length === 1 ? 'run' : 'runs'}</span><span />
          </div>
          {runs.map(run => {
            const entries = Object.entries(run.results) as [ProviderId, SynthResult | null][];
            const ttfbs = entries.flatMap(([, r]) => (r?.ok ? [r.ttfb!] : []));
            const finished = entries.every(([, r]) => r);
            const best = finished && entries.length > 1 && ttfbs.length ? Math.min(...ttfbs) : null;
            return (
              <article className="card" key={run.id}>
                <header className="run-head">
                  <time className="mono muted">{run.time}</time>
                  <span className="run-text"><TaggedText text={run.text} /></span>
                </header>
                <div className="run-grid">
                  {entries.map(([pid, r]) => (
                    <ResultCell key={pid} id={pid} run={run} result={r} best={best} onRetry={() => speak(run.id, pid, run.text)} />
                  ))}
                </div>
              </article>
            );
          })}
        </>
      ) : (
        <EmptyState icon={AudioLines} title="No results yet">
          Generate a line and every enabled provider's take appears here, side by side.
        </EmptyState>
      )}
    </>
  );
}
