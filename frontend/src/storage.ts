import { useEffect, useState, type Dispatch, type SetStateAction } from 'react';
import { PROVIDER_IDS, defaultProvider, defaultSettings, newLlm } from './providers';
import type { ProviderId, Settings } from './types';

export const KEYS = {
  settings: 'ttsPlayground.v2.settings',
  oldSettings: 'ttsPlayground.settings.v1', // flat form-field map from the previous UI
  results: 'ttsPlayground.results.v1',
  cases: 'ttsPlayground.customCases.v1',
  topTab: 'ttsPlayground.v2.topTab',
  health: 'ttsPlayground.v2.health',
  sidebar: 'ttsPlayground.v2.sidebarExpanded',
};

export function readJSON<T>(key: string): T | undefined {
  try {
    const raw = localStorage.getItem(key);
    return raw ? (JSON.parse(raw) as T) : undefined;
  } catch {
    return undefined;
  }
}

export function writeJSON(key: string, value: unknown) {
  try {
    localStorage.setItem(key, JSON.stringify(value));
  } catch (e) {
    console.warn('Could not save', key, e);
  }
}

/** useState that is saved to localStorage on every change. */
export function usePersistentState<T>(key: string, initial: () => T): [T, Dispatch<SetStateAction<T>>] {
  const [value, setValue] = useState<T>(() => readJSON<T>(key) ?? initial());
  useEffect(() => writeJSON(key, value), [key, value]);
  return [value, setValue];
}

/**
 * Settings always go through loadSettings(), never straight from storage: saved settings can come from
 * an older version that lacks newer providers or options, which would crash the page.
 */
export function usePersistentSettings(): [Settings, Dispatch<SetStateAction<Settings>>] {
  const [value, setValue] = useState<Settings>(loadSettings);
  useEffect(() => writeJSON(KEYS.settings, value), [value]);
  return [value, setValue];
}

/** Saved settings merged over defaults; carries over URLs/keys typed into the previous version of the UI. */
export function loadSettings(): Settings {
  const defaults = defaultSettings();
  const saved = readJSON<Partial<Settings>>(KEYS.settings);
  if (saved) {
    // Providers that no longer exist (VoxCPM, Qwen) are dropped here, including their saved keys.
    const s: Settings = {
      ...defaults, ...saved,
      providers: { ...defaults.providers },
      load: { ...defaults.load },
      sim: {
        ...defaults.sim, ...saved.sim,
        on: { ...defaults.sim.on, ...saved.sim?.on },
        steps: { ...defaults.sim.steps, ...saved.sim?.steps },
      },
      stt: { ...defaults.stt, ...saved.stt },
      full: { ...defaults.full, ...saved.full },
      llms: Array.isArray(saved.llms) && saved.llms.length
        ? saved.llms.map((l, i) => ({ ...newLlm(l.id || `llm-${i + 1}`, `LLM ${i + 1}`), ...l }))
        : defaults.llms,
      llmLoad: { ...defaults.llmLoad, ...saved.llmLoad },
      convo: { ...defaults.convo, ...saved.convo },
    };
    for (const id of PROVIDER_IDS) {
      s.providers[id] = { ...defaults.providers[id], ...saved.providers?.[id] };
      s.load[id] = { ...defaults.load[id], ...saved.load?.[id] };
    }
    return s;
  }
  const old = readJSON<Record<string, string | boolean>>(KEYS.oldSettings);
  if (!old) return defaults;
  const str = (k: string, fallback: string) => (typeof old[k] === 'string' ? (old[k] as string) : fallback);
  const bool = (k: string, fallback: boolean) => (typeof old[k] === 'boolean' ? (old[k] as boolean) : fallback);
  for (const id of PROVIDER_IDS as ProviderId[]) {
    const d = defaultProvider(id);
    defaults.providers[id] = {
      ...d,
      enabled: bool(`${id}-enabled`, d.enabled),
      url: str(`${id}-url`, d.url),
      apiKey: str(`${id}-key`, d.apiKey),
      model: str(`${id}-model`, d.model),
      format: str(`${id}-format`, d.format) === 'wav' ? 'wav' : 'mp3',
      authType: str(`${id}-auth`, d.authType) as Settings['providers'][ProviderId]['authType'],
      bodyTemplate: str(`${id}-body`, d.bodyTemplate),
      audioField: str(`${id}-audiofield`, d.audioField),
      pcmRate: str(`${id}-pcmrate`, d.pcmRate),
      timeout: str(`${id}-timeout`, d.timeout),
      insecure: bool(`${id}-insecure`, d.insecure),
      tagMode: str(`${id}-tagmode`, d.tagMode) as Settings['providers'][ProviderId]['tagMode'],
    };
    defaults.load[id] = {
      on: bool(`lt-${id}-on`, defaults.load[id].on),
      rps: str(`lt-${id}-rps`, defaults.load[id].rps),
      total: str(`lt-${id}-total`, defaults.load[id].total),
    };
  }
  defaults.suiteConcurrency = str('suite-concurrency', defaults.suiteConcurrency);
  return defaults;
}
