import { BrainCircuit, ChevronDown, SlidersHorizontal, Trash2 } from 'lucide-react';
import { fmtAgo, fmtMs } from '../api';
import { CheckboxField, Field, SecretInput, SelectField } from '../ui';
import { HealthStatus } from './SttSetup';
import type { EnvInfo, Health, LlmConfig, Settings } from '../types';

/** A connection test's result, with what the LLM said and the models it offered. */
export type LlmHealth = Health & { answer?: string; model?: string; tokPerS?: number };

/** What the server needs to reach an LLM. Keys travel only in this request's body. */
export const llmTarget = (l: LlmConfig) => ({ name: l.name.trim() || 'LLM', url: l.url.trim(), apiKey: l.apiKey.trim(), model: l.model.trim(), insecure: l.insecure });

/** The LLM with this id, or the first one when it was removed. */
export const llmById = (settings: Settings, id: string): LlmConfig | undefined =>
  settings.llms.find(l => l.id === id) ?? settings.llms[0];

export const hostOf = (url: string) => { try { return new URL(url).host; } catch { return url; } };

/** Asks the LLM one short question, as the pages will. */
export async function testLlm(llm: LlmConfig): Promise<{ health: LlmHealth; models: string[] }> {
  const at = Date.now();
  try {
    const res = await fetch('/api/llm/test', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(llmTarget(llm)) });
    if (!res.headers.get('Content-Type')?.includes('json')) {
      return { health: { ok: false, at, error: 'The running server is an older version. Close the app and start it again with start.bat.' }, models: [] };
    }
    const data = await res.json();
    const models: string[] = data.models ?? [];
    if (!data.ok) return { health: { ok: false, at, error: data.error || `HTTP ${res.status}` }, models };
    return { health: { ok: true, at, ms: data.ms, answer: data.answer, model: data.model, tokPerS: data.tokPerS }, models };
  } catch (e) {
    return { health: { ok: false, at, error: `Server not reachable (${(e as Error).message})` }, models: [] };
  }
}

/** Picks one of the LLMs set up on the Providers page. */
export function LlmPicker({ id, settings, value, onChange, openSetup, label }: {
  id: string;
  settings: Settings;
  value: string;
  onChange: (id: string) => void;
  openSetup: (llmId: string) => void;
  label: string;
}) {
  const chosen = llmById(settings, value);
  return (
    <div className="llm-picker" id={id}>
      <SelectField className="select-conn" value={chosen?.id ?? ''} ariaLabel={label} icon={BrainCircuit} onValueChange={onChange}
        options={settings.llms.map(l => ({ value: l.id, label: l.name || 'LLM' }))} />
      <span className={`mono llm-picker-what ${chosen?.url.trim() ? 'muted' : 'c-warn'}`}>
        {chosen?.url.trim() ? `${hostOf(chosen.url.trim())} · ${chosen.model.trim() || 'no model yet'}` : 'no address yet'}
      </span>
      <button type="button" className="btn-link btn-link-sm" onClick={() => openSetup(chosen?.id ?? '')}>
        <SlidersHorizontal size={13} />Change in Providers
      </button>
    </div>
  );
}

/** The Providers page's panel for one LLM. */
export function LlmSetup({ llm, update, remove, canRemove, env, health, testing, now, onTest, models }: {
  llm: LlmConfig;
  update: (patch: Partial<LlmConfig>) => void;
  remove: () => void;
  canRemove: boolean;
  env: EnvInfo;
  health?: LlmHealth;
  testing: boolean;
  now: number;
  onTest: () => void;
  models: string[];
}) {
  const e = env.llm;
  const listId = `llm-models-${llm.id}`;
  return (
    <section className="card provider-detail" id="f-llm-card">
      <div className="provider-head">
        <div className="provider-head-main">
          <div className="provider-name"><h2>{llm.name || 'LLM'}</h2><span className="kind-tag">LLM</span></div>
          <div className="provider-status">
            <HealthStatus health={health} testing={testing} />
            {health && !testing && (
              <>
                {health.ok && <span className="mono">first word {fmtMs(health.ms!)}</span>}
                <span>· tested {fmtAgo(health.at, now)}</span>
              </>
            )}
          </div>
        </div>
        <span className="grow" />
        {canRemove && (
          <button type="button" className="btn btn-md" onClick={remove} title="Remove this LLM">
            <Trash2 size={15} />Remove
          </button>
        )}
        <button type="button" id="f-llm-test" className="btn btn-md" disabled={testing} onClick={onTest}>
          <BrainCircuit size={15} />{testing ? 'Testing…' : 'Test connection'}
        </button>
      </div>

      {health && !testing && (
        <div className="provider-error">
          {health.ok ? (
            <div className="llm-said"><span className="muted">{health.model} said:</span> {health.answer}</div>
          ) : (
            <div className="error-box"><b>{health.error}</b></div>
          )}
        </div>
      )}

      <div className="provider-body">
        <div className="section section-rule">
          <div className="overline">Connection</div>
          <Field id="f-llm-name" label="Name" hint="Shown when you pick an LLM on the test pages.">
            <input className="input" aria-label="LLM name" value={llm.name} onChange={ev => update({ name: ev.target.value })} placeholder="My LLM" />
          </Field>
          <Field id="f-llm-url" label="Address" hint="An OpenAI-compatible server, such as vLLM, Ollama or LM Studio. Usually ends in /v1.">
            <input className="input mono-input" aria-label="LLM address" value={llm.url} spellCheck={false}
              onChange={ev => update({ url: ev.target.value })}
              placeholder={e?.url ? `${e.url} (from .env)` : 'https://<host>/v1'} />
          </Field>
          <Field id="f-llm-key" label="API key" hint="Optional. Sent as Authorization: Bearer. Leave empty if your server has no key.">
            <SecretInput value={llm.apiKey} onChange={v => update({ apiKey: v })}
              placeholder={e?.apiKey ? `Using ${e.keyVar} from .env` : 'No key'} />
          </Field>
        </div>
        <div className="section">
          <div className="overline">Model</div>
          <Field id="f-llm-model" label="Model" hint={models.length ? `The server offers ${models.length}: pick from the list.` : 'Test the connection to list the server\'s models.'}>
            <span className="combo">
              <input className="input mono-input" aria-label="LLM model" list={listId} value={llm.model} spellCheck={false}
                onChange={ev => update({ model: ev.target.value })} placeholder={e?.model || 'the model name'} />
              <ChevronDown size={14} />
            </span>
            <datalist id={listId}>{models.map(m => <option key={m} value={m} />)}</datalist>
          </Field>
          <div id="f-llm-insecure">
            <CheckboxField checked={llm.insecure} onCheckedChange={v => update({ insecure: v })}>
              Skip TLS certificate check <span className="muted">(self-signed only)</span>
            </CheckboxField>
          </div>
        </div>
      </div>
    </section>
  );
}
