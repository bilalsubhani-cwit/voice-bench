import { providerConfig } from './providers';
import { applyTagMode } from './tags';
import type { ProviderId, ProviderSettings, SynthResult } from './types';

export async function synthesize(provider: ProviderId, s: ProviderSettings, rawText: string, label: string): Promise<SynthResult> {
  const text = applyTagMode(rawText, s.tagMode);
  const base = { provider, sentText: text, at: new Date().toISOString() };
  if (!text) return { ...base, ok: false, error: 'Nothing left to send after removing tags' };
  try {
    const res = await fetch('/api/tts', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ provider, config: providerConfig(provider, s), text, label }),
    });
    if (!res.ok) {
      const err = await res.json().catch(() => ({}));
      return { ...base, ok: false, error: err.error || `HTTP ${res.status}`, detail: err.detail || '' };
    }
    const blob = await res.blob();
    const h = (name: string) => decodeURIComponent(res.headers.get(name) || '');
    return {
      ...base,
      ok: true,
      model: h('X-Model'),
      file: h('X-File'),
      ttfb: Number(h('X-TTFB-Ms')),
      total: Number(h('X-Total-Ms')),
      bytes: blob.size,
      warning: h('X-Warning'),
    };
  } catch (e) {
    return { ...base, ok: false, error: `Playground server not reachable. Is it still running? (${(e as Error).message})` };
  }
}

export const audioUrl = (file: string) => `/outputs/${file.split('/').map(encodeURIComponent).join('/')}`;
export const fmtMs = (ms: number) => (ms >= 1000 ? `${(ms / 1000).toFixed(2)} s` : `${ms} ms`);
/** One decimal place, for tight table cells: 1900 -> "1.9 s" */
export const fmtMsShort = (ms: number) => (ms >= 1000 ? `${(ms / 1000).toFixed(1)} s` : `${ms} ms`);
export const fmtBytes = (b: number) => (b >= 1048576 ? `${(b / 1048576).toFixed(1)} MB` : `${Math.max(1, Math.round(b / 1024))} KB`);
/** 45 -> "45 s", 540 -> "9 min", 95 -> "1 min 35 s" */
export function fmtDuration(seconds: number): string {
  if (seconds < 59.5) return `${seconds.toFixed(seconds < 9.95 ? 1 : 0)} s`;
  const s = Math.round(seconds);
  return s % 60 ? `${Math.floor(s / 60)} min ${s % 60} s` : `${s / 60} min`;
}
/** A countdown: 45 -> "45 s", 125 -> "2 min 5 s", 4000 -> "1 h 6 min" */
export function fmtLeft(seconds: number): string {
  const s = Math.max(0, Math.round(seconds));
  if (s < 60) return `${s} s`;
  return s < 3600 ? `${Math.floor(s / 60)} min ${s % 60} s` : `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} min`;
}
/** 1 -> "1 s", 100 -> "1m 40s" */
export function fmtCompact(seconds: number): string {
  const s = Math.max(1, Math.round(seconds));
  return s < 60 ? `${s} s` : `${Math.floor(s / 60)}m ${s % 60}s`;
}
/** 22 -> "0m 22s" */
export const fmtElapsed = (seconds: number) => `${Math.floor(seconds / 60)}m ${String(Math.floor(seconds % 60)).padStart(2, '0')}s`;
/** 22 -> "0:22" */
export const fmtClock = (seconds: number) => `${Math.floor(seconds / 60)}:${String(Math.floor(seconds % 60)).padStart(2, '0')}`;
export function fmtAgo(at: number, now: number): string {
  const min = Math.floor((now - at) / 60000);
  if (min < 1) return 'just now';
  if (min < 60) return `${min} min ago`;
  if (min < 1440) return `${Math.floor(min / 60)} h ago`;
  const days = Math.floor(min / 1440);
  return `${days} ${days === 1 ? 'day' : 'days'} ago`;
}
export const stamp = () => new Date().toISOString().slice(0, 16).replace(/[:T]/g, '-');

export function download(name: string, content: string, type: string) {
  const a = document.createElement('a');
  a.href = URL.createObjectURL(new Blob([content], { type }));
  a.download = name;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(a.href), 2000);
}
