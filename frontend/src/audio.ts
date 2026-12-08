import { useEffect, useState, useSyncExternalStore } from 'react';

/* ------------------------------------------------------------------ playback
   One shared <audio> element, so starting a clip stops the one before it. */

interface PlayerState { url: string | null; playing: boolean; time: number; duration: number }
const IDLE: PlayerState = { url: null, playing: false, time: 0, duration: 0 };

let state = IDLE;
let audio: HTMLAudioElement | null = null;
const listeners = new Set<() => void>();

function set(patch: Partial<PlayerState>) {
  state = { ...state, ...patch };
  listeners.forEach(fn => fn());
}

function element(): HTMLAudioElement {
  if (audio) return audio;
  const a = new Audio();
  const sync = () => set({ playing: !a.paused && !a.ended, time: a.currentTime, duration: Number.isFinite(a.duration) ? a.duration : 0 });
  for (const event of ['play', 'pause', 'timeupdate', 'durationchange', 'seeked']) a.addEventListener(event, sync);
  a.addEventListener('ended', () => { a.currentTime = 0; set({ playing: false, time: 0 }); });
  a.addEventListener('error', () => set({ playing: false }));
  audio = a;
  return a;
}

function load(url: string): HTMLAudioElement {
  const a = element();
  if (state.url !== url || a.error) {
    a.src = url;
    set({ url, playing: false, time: 0, duration: 0 });
  }
  return a;
}

/** Play or pause a clip. Rejects if the file can't be played (for example, it was deleted from outputs/). */
export async function togglePlay(url: string): Promise<void> {
  if (state.url === url && audio && !audio.paused) {
    audio.pause();
    return;
  }
  try {
    await load(url).play();
  } catch (e) {
    if ((e as Error).name !== 'AbortError') throw e; // AbortError: another clip was started first
  }
}

export function seek(url: string, seconds: number) {
  load(url).currentTime = Math.max(0, seconds);
}

const subscribe = (fn: () => void) => { listeners.add(fn); return () => { listeners.delete(fn); }; };

/** Playback state of one clip. Clips that aren't loaded don't re-render while another one plays. */
export const usePlayer = (url: string) => useSyncExternalStore(subscribe, () => (state.url === url ? state : IDLE));

/* ------------------------------------------------------------------ waveforms */

export const WAVE_BARS = 56;
export interface Clip { peaks: number[]; duration: number } // peaks are 0..1

const clips = new Map<string, Promise<Clip>>();

async function decode(url: string): Promise<Clip> {
  const res = await fetch(url);
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  const buffer = await new OfflineAudioContext(1, 1, 44100).decodeAudioData(await res.arrayBuffer());
  const samples = buffer.getChannelData(0);
  const size = samples.length / WAVE_BARS;
  const levels = Array.from({ length: WAVE_BARS }, (_, i) => {
    const from = Math.floor(i * size), to = Math.floor((i + 1) * size);
    let sum = 0;
    for (let j = from; j < to; j++) sum += samples[j] * samples[j];
    return Math.sqrt(sum / Math.max(1, to - from));
  });
  const loudest = Math.max(...levels);
  return { peaks: levels.map(l => (loudest ? l / loudest : 0)), duration: buffer.duration };
}

/** The clip's real waveform and length; null while loading or if the browser can't decode it. */
export function useClip(url: string): Clip | null {
  const [clip, setClip] = useState<Clip | null>(null);
  useEffect(() => {
    let current = true;
    setClip(null);
    let pending = clips.get(url);
    if (!pending) {
      pending = decode(url);
      clips.set(url, pending);
    }
    pending.then(c => { if (current) setClip(c); }).catch(e => {
      clips.delete(url); // try again next time
      console.warn('Could not draw the waveform for', url, e);
    });
    return () => { current = false; };
  }, [url]);
  return clip;
}
