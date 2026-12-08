import { useCallback, useEffect, useRef, useState } from 'react';
import { Ledger } from '../ui';
import { STEP_TONE } from './CallSimTab';
import type { PercentilesP95, SimStepSnapshot } from '../types';

// Pieces shared by the LLM load test and the LLM call simulation pages.

type Status = SimStepSnapshot['status'];

export const p3 = (p?: PercentilesP95) => (p?.p50 != null ? `${p.p50} / ${p.p95 ?? '—'} / ${p.p99}` : '—');
export const p2 = (p?: PercentilesP95) => (p?.p50 != null ? `${p.p50} / ${p.p95 ?? '—'}` : '—');
export const flag = (n: number, tone: string) => (n ? `${tone} strong` : 'muted');
export const num = (v: number | null | undefined) => (v == null ? '—' : String(v));

/** The steps as a row of nodes: passed, failed, skipped. */
export function Ladder({ items }: { items: { n: number; status: Status; note: string }[] }) {
  return (
    <div className="scroll-x">
      <div className="ladder" style={{ minWidth: items.length * 84 }}>
        {items.map((s, i) => (
          <div key={s.n} className={`ladder-step is-${s.status} tone-${STEP_TONE[s.status]}`}>
            {i > 0 && <span className="ladder-line" />}
            <span className="ladder-node">{s.n}</span>
            <span className="ladder-label">{s.status}</span>
            <span className="mono muted">{s.note}</span>
          </div>
        ))}
      </div>
    </div>
  );
}

export type Column<T> = { head: string; title?: string; cell: (s: T) => string | number; tone?: (s: T) => string };

/** One row per step. */
export function StepGrid<T extends { status: Status }>({ steps, n, head, columns, ran, minWidth }: {
  steps: T[]; n: (s: T) => number; head: string; columns: Column<T>[]; ran: (s: T) => boolean; minWidth: number;
}) {
  const grid = { gridTemplateColumns: `70px 90px repeat(${columns.length}, minmax(0, 1fr))` };
  return (
    <div className="scroll-x">
      <div style={{ minWidth }}>
        <div className="table-head sim-row" style={grid}>
          <span>{head}</span><span>Result</span>
          {columns.map(c => <span key={c.head} className="num" title={c.title}>{c.head}</span>)}
        </div>
        {steps.map(s => {
          const did = ran(s);
          return (
            <div className="sim-row sim-step" style={grid} key={n(s)}>
              <span className="sim-calls">{n(s)}</span>
              <Ledger tone={STEP_TONE[s.status]}>{s.status}</Ledger>
              {columns.map(c => (
                <span key={c.head} className={`num ${did ? c.tone?.(s) ?? '' : 'muted'}`}>{did ? c.cell(s) : '—'}</span>
              ))}
            </div>
          );
        })}
      </div>
    </div>
  );
}

/** Each step's errors, counted. */
export function StepErrors({ steps }: { steps: { n: number; errors: [string, number][]; unit: string }[] }) {
  return (
    <>
      {steps.filter(s => s.errors.length).map(s => (
        <details className="sim-errors" key={s.n} open>
          <summary>{s.n} {s.unit}: errors</summary>
          <ul>{s.errors.map(([msg, count]) => <li key={msg}><b>{count} ×</b> {msg}</li>)}</ul>
        </details>
      ))}
    </>
  );
}

/** Polls a run's status every second while it runs. */
export function useRun<T extends { running: boolean }>(base: string) {
  const [snap, setSnap] = useState<T | null>(null);
  const [lost, setLost] = useState(false);
  const timer = useRef<number | undefined>(undefined);

  const poll = useCallback(async () => {
    window.clearTimeout(timer.current);
    try {
      const res = await fetch(`/api/${base}/status`);
      if (!res.ok || !res.headers.get('Content-Type')?.includes('json')) throw new Error(`HTTP ${res.status}`);
      const data: T = await res.json();
      setSnap(data);
      setLost(false);
      if (data.running) timer.current = window.setTimeout(poll, 1000);
    } catch {
      setLost(true);
    }
  }, [base]);
  useEffect(() => { poll(); return () => window.clearTimeout(timer.current); }, [poll]);

  /** Starts a run; returns an error to show, or ''. */
  const start = async (body: unknown): Promise<string> => {
    try {
      const res = await fetch(`/api/${base}/start`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
      if (!res.headers.get('Content-Type')?.includes('json')) return 'The running server is an older version. Close the app and start it again with start.bat.';
      const data = await res.json();
      if (!res.ok) return data.error || `HTTP ${res.status}`;
      setSnap(data);
      setLost(false);
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(poll, 1000);
      return '';
    } catch (e) {
      return `Server not reachable (${(e as Error).message})`;
    }
  };

  const stop = async (): Promise<boolean> => {
    const data = await fetch(`/api/${base}/stop`, { method: 'POST' }).then(r => r.json()).catch(() => null);
    if (data) setSnap(data);
    return !!data;
  };

  return { snap, lost, start, stop };
}

/** A CSV with a BOM, so spreadsheets read it as UTF-8. */
export function toCsv<T>(rows: T[], columns: (keyof T)[]): string {
  const esc = (v: unknown) => `"${String(v ?? '').replace(/"/g, '""')}"`;
  return `﻿${[columns.join(','), ...rows.map(r => columns.map(c => esc(r[c])).join(','))].join('\r\n')}`;
}
