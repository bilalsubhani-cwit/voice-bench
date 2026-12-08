import { useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react';
import { Collapsible, ToggleGroup } from 'radix-ui';
import { Check, ChevronDown, ChevronRight, KeyRound, Plus, RotateCcw, Volume2 } from 'lucide-react';
import { HealthStatus, SttSetup, testStt } from './SttSetup';
import { LlmSetup, hostOf, testLlm, type LlmHealth } from './LlmSetup';
import { audioUrl, fmtAgo, fmtMs, synthesize } from '../api';
import { togglePlay } from '../audio';
import { AUTH_TYPES, CHATTERBOX_URL, DEEPGRAM_MODELS, DEFAULT_BODY, PROVIDERS, TAG_MODES, newLlm, providerName } from '../providers';
import { CheckboxField, Field, HeaderActions, SecretInput, SelectField, SwitchField, UnitBox, useToast } from '../ui';
import type { EnvInfo, Health, HealthMap, LlmConfig, ProviderId, ProviderSettings, SetupPage, Settings, SttSettings } from '../types';

/** The voice named in a self-hosted request body. */
const bodyVoice = (body: string) => body.match(/"voice"\s*:\s*"([^"]*)"/)?.[1] || 'custom request';

export function ProvidersTab({ active, settings, setSettings, env, health, setHealth, selected, setSelected }: {
  active: boolean;
  settings: Settings;
  setSettings: (fn: (s: Settings) => Settings) => void;
  env: EnvInfo;
  health: HealthMap;
  setHealth: Dispatch<SetStateAction<HealthMap>>;
  selected: SetupPage;
  setSelected: (id: SetupPage) => void;
}) {
  const toast = useToast();
  const [testing, setTesting] = useState<Partial<Record<ProviderId, boolean>>>({});
  const [adv, setAdv] = useState(false);
  const [now, setNow] = useState(Date.now);
  // Goes up whenever a provider's connection settings change, so a test of the old settings is ignored.
  const edits = useRef<Partial<Record<ProviderId, number>>>({});
  const [sttHealth, setSttHealth] = useState<Health>();
  const [sttTesting, setSttTesting] = useState(false);
  const sttEdits = useRef(0);
  const [llmHealth, setLlmHealth] = useState<Record<string, LlmHealth>>({});
  const [llmTesting, setLlmTesting] = useState<Record<string, boolean>>({});
  const [llmModels, setLlmModels] = useState<Record<string, string[]>>({});
  const llmEdits = useRef<Record<string, number>>({});

  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), 30000); // keeps "tested 2 min ago" current
    return () => window.clearInterval(t);
  }, []);
  useEffect(() => { setAdv(false); }, [selected]);

  const showStt = selected === 'stt';
  const llmId = selected.startsWith('llm:') ? selected.slice(4) : '';
  const llm = settings.llms.find(l => l.id === llmId);
  const id: ProviderId = selected === 'deepgram' || selected === 'chatterbox' ? selected : 'chatterbox';
  const { name, selfHosted } = PROVIDERS.find(p => p.id === id)!;
  const s = settings.providers[id];
  const e = env[id];
  const h = health[id];
  const f = (field: string) => `f-${id}-${field}`;
  const kind = (self: boolean) => (self ? 'Self-hosted' : 'Cloud API');

  const patch = (p: Partial<ProviderSettings>) =>
    setSettings(prev => ({ ...prev, providers: { ...prev.providers, [id]: { ...prev.providers[id], ...p } } }));

  /** A change that makes the last connection test out of date. */
  const update = (p: Partial<ProviderSettings>) => {
    patch(p);
    edits.current[id] = (edits.current[id] ?? 0) + 1;
    setHealth(prev => {
      if (!prev[id]) return prev;
      const next = { ...prev };
      delete next[id];
      return next;
    });
  };

  async function test() {
    const version = edits.current[id] ?? 0;
    setTesting(t => ({ ...t, [id]: true }));
    const r = await synthesize(id, s, 'Hello! This is a quick connection test.', 'connection-test');
    setTesting(t => ({ ...t, [id]: false }));
    if ((edits.current[id] ?? 0) !== version) {
      toast(`${providerName(id)} settings changed during the test. Test again to check them.`);
      return;
    }
    const at = Date.now();
    setNow(at);
    if (r.ok) {
      setHealth(prev => ({ ...prev, [id]: { ok: true, at, ms: r.total! } }));
      toast(`${providerName(id)} connected · ${fmtMs(r.total!)}`, 'success');
      togglePlay(audioUrl(r.file!)).catch(() => {});
    } else {
      setHealth(prev => ({ ...prev, [id]: { ok: false, at, error: r.error, detail: r.detail } }));
      toast(`${providerName(id)}: ${r.error}`, 'error');
    }
  }

  const updateStt = (p: Partial<SttSettings>) => {
    setSettings(prev => ({ ...prev, stt: { ...prev.stt, ...p } }));
    sttEdits.current++;
    setSttHealth(undefined);
  };

  async function testOwnStt() {
    const version = sttEdits.current;
    setSttTesting(true);
    const r = await testStt(settings.stt);
    setSttTesting(false);
    if (sttEdits.current !== version) return toast('Own STT settings changed during the test. Test again to check them.');
    setNow(r.at);
    setSttHealth(r);
    if (r.ok) toast(`Own STT connected · ${fmtMs(r.ms!)}`, 'success');
    else toast(`Own STT: ${r.error}`, 'error');
  }

  const patchLlm = (lid: string, p: Partial<LlmConfig>) =>
    setSettings(prev => ({ ...prev, llms: prev.llms.map(l => (l.id === lid ? { ...l, ...p } : l)) }));

  /** A change that makes the last connection test out of date (a new name doesn't). */
  const updateLlm = (lid: string, p: Partial<LlmConfig>) => {
    patchLlm(lid, p);
    if (p.name !== undefined && Object.keys(p).length === 1) return; // renaming doesn't change the connection
    llmEdits.current[lid] = (llmEdits.current[lid] ?? 0) + 1;
    setLlmHealth(prev => { const next = { ...prev }; delete next[lid]; return next; });
  };

  const addLlm = () => {
    const lid = `llm-${Date.now().toString(36)}`;
    setSettings(prev => ({ ...prev, llms: [...prev.llms, newLlm(lid, `LLM ${prev.llms.length + 1}`)] }));
    setSelected(`llm:${lid}`);
  };

  const removeLlm = (lid: string) => {
    setSettings(prev => ({ ...prev, llms: prev.llms.filter(l => l.id !== lid) }));
    setSelected('chatterbox');
  };

  async function testOneLlm(target: LlmConfig) {
    const lid = target.id;
    const version = llmEdits.current[lid] ?? 0;
    setLlmTesting(t => ({ ...t, [lid]: true }));
    const { health: r, models } = await testLlm(target);
    setLlmTesting(t => ({ ...t, [lid]: false }));
    if (models.length) setLlmModels(m => ({ ...m, [lid]: models }));
    if ((llmEdits.current[lid] ?? 0) !== version) return toast(`${target.name} settings changed during the test. Test again to check them.`);
    setNow(r.at);
    setLlmHealth(h => ({ ...h, [lid]: r }));
    if (r.ok) {
      if (!target.model.trim() && r.model) patchLlm(lid, { model: r.model }); // the model it just answered with
      toast(`${target.name} answered · first word ${fmtMs(r.ms!)}`, 'success');
    } else toast(`${target.name}: ${r.error}`, 'error');
  }

  const advSummary = [
    s.audioField.trim() || 'auto-detect',
    ...(s.pcmRate.trim() ? [`${s.pcmRate.trim()} Hz`] : []),
    `${s.timeout.trim() || '120'} s`,
    s.insecure ? 'TLS not checked' : 'TLS verified',
  ].join(' · ');
  const bodyLines = s.bodyTemplate.split('\n').length;
  const tagField = (hint?: string) => (
    <Field id={f('tagMode')} label="Emotion tags" hint={hint}>
      <SelectField value={s.tagMode} ariaLabel="Emotion tags" options={TAG_MODES}
        onValueChange={v => patch({ tagMode: v as ProviderSettings['tagMode'] })} />
    </Field>
  );

  return (
    <div className="providers">
      <HeaderActions show={active}>
        <span className="saved-note"><Check size={13} />Saved to this browser</span>
      </HeaderActions>

      <div className="provider-side">
        <section className="card">
          <div className="card-bar">
            <span className="card-title">Providers</span>
            <span className="mono muted">{PROVIDERS.filter(p => settings.providers[p.id].enabled).length} enabled</span>
          </div>
          {PROVIDERS.map(p => {
            const ps = settings.providers[p.id];
            const ph = health[p.id];
            return (
              <button type="button" key={p.id} onClick={() => setSelected(p.id)} aria-pressed={p.id === selected}
                className={`provider-row ${p.id === selected ? 'is-selected' : ''} ${ps.enabled ? '' : 'is-off'}`}>
                <span className="provider-row-main">
                  <span className="card-title">{p.name}</span>
                  <span className="provider-kind">{kind(p.selfHosted)} · <span className="mono">{p.selfHosted ? bodyVoice(ps.bodyTemplate) : ps.model}</span></span>
                </span>
                <span className="provider-row-status">
                  <HealthStatus health={ph} testing={!!testing[p.id]} />
                  <span className="mono muted">{ph?.ok && !testing[p.id] ? fmtMs(ph.ms!) : '—'}</span>
                </span>
              </button>
            );
          })}
        </section>
        <section className="card">
          <div className="card-bar"><span className="card-title">Speech-to-text</span></div>
          <button type="button" onClick={() => setSelected('stt')} aria-pressed={showStt}
            className={`provider-row ${showStt ? 'is-selected' : ''}`}>
            <span className="provider-row-main">
              <span className="card-title">Own STT</span>
              <span className="provider-kind">Self-hosted · <span className="mono">{settings.stt.model.trim() || env.stt?.model || 'nemotron-en'}</span></span>
            </span>
            <span className="provider-row-status">
              <HealthStatus health={sttHealth} testing={sttTesting} />
              <span className="mono muted">{sttHealth?.ok && !sttTesting ? fmtMs(sttHealth.ms!) : '—'}</span>
            </span>
          </button>
        </section>
        <section className="card">
          <div className="card-bar">
            <span className="card-title">LLMs</span>
            <span className="grow" />
            <button type="button" id="f-llm-add" className="btn-link btn-link-sm" onClick={addLlm}><Plus size={13} />Add LLM</button>
          </div>
          {settings.llms.map(l => {
            const lh = llmHealth[l.id];
            const on = selected === `llm:${l.id}`;
            return (
              <button type="button" key={l.id} onClick={() => setSelected(`llm:${l.id}`)} aria-pressed={on}
                className={`provider-row ${on ? 'is-selected' : ''}`}>
                <span className="provider-row-main">
                  <span className="card-title">{l.name || 'LLM'}</span>
                  <span className="provider-kind">
                    {l.url.trim() ? hostOf(l.url.trim()) : 'No address yet'} · <span className="mono">{l.model.trim() || 'no model'}</span>
                  </span>
                </span>
                <span className="provider-row-status">
                  <HealthStatus health={lh} testing={!!llmTesting[l.id]} />
                  <span className="mono muted">{lh?.ok && !llmTesting[l.id] ? fmtMs(lh.ms!) : '—'}</span>
                </span>
              </button>
            );
          })}
        </section>
        <div className="key-note">
          <KeyRound size={15} />
          <span>Keys stay in this browser. Put them in <code>.env</code> to keep them out of it entirely.</span>
        </div>
      </div>

      {showStt ? (
        <SttSetup settings={settings} update={updateStt} env={env} health={sttHealth} testing={sttTesting} now={now} onTest={testOwnStt} />
      ) : llm ? (
        <LlmSetup key={llm.id} llm={llm} update={p => updateLlm(llm.id, p)} remove={() => removeLlm(llm.id)} canRemove={settings.llms.length > 1}
          env={env} health={llmHealth[llm.id]} testing={!!llmTesting[llm.id]} now={now} onTest={() => testOneLlm(llm)} models={llmModels[llm.id] ?? []} />
      ) : (
        <section className="card provider-detail" id={f('card')}>
          <div className="provider-head">
            <div className="provider-head-main">
              <div className="provider-name"><h2>{name}</h2><span className="kind-tag">{kind(selfHosted)}</span></div>
              <div className="provider-status">
                <HealthStatus health={h} testing={!!testing[id]} />
                {h && !testing[id] && (
                  <>
                    {h.ok && <span className="mono">{fmtMs(h.ms!)}</span>}
                    <span>· tested {fmtAgo(h.at, now)}</span>
                  </>
                )}
              </div>
            </div>
            <span className="grow" />
            <div id={f('enabled')}>
              <SwitchField label={s.enabled ? 'Enabled' : 'Disabled'} checked={s.enabled} onCheckedChange={v => patch({ enabled: v })} />
            </div>
            <button type="button" id="f-provider-test" className="btn btn-md" disabled={testing[id]} onClick={test}>
              <Volume2 size={15} />{testing[id] ? 'Testing…' : 'Test connection'}
            </button>
          </div>

          {h && !h.ok && !testing[id] && (
            <div className="provider-error">
              <div className="error-box"><b>{h.error}</b>{h.detail && <pre>{h.detail}</pre>}</div>
            </div>
          )}

          <div className={`provider-body ${s.enabled ? '' : 'is-off'}`} inert={!s.enabled}>
            <div className="section section-rule">
              <div className="overline">Connection</div>
              <Field id={f('url')} label="URL"
                title={selfHosted ? 'The full endpoint, including the path. Call simulation finds the streaming address from it.' : undefined}>
                <input className="input mono-input" aria-label="URL" value={s.url} spellCheck={false}
                  placeholder={e?.url ? `${e.url} (from .env)` : selfHosted ? CHATTERBOX_URL : 'https://api.deepgram.com/v1/speak'}
                  onChange={ev => update({ url: ev.target.value })} />
              </Field>
              <Field id={f('apiKey')} label="API key">
                <SecretInput key={id} value={s.apiKey} onChange={v => update({ apiKey: v })}
                  placeholder={e?.apiKey ? `Using ${e.keyVar} from .env` : `${name} API key`} />
              </Field>
            </div>

            {!selfHosted && (
              <div className="section">
                <div className="overline">Voice &amp; format</div>
                <div className="pair">
                  <Field id={f('model')} label="Model / voice">
                    <span className="combo">
                      <input className="input mono-input" aria-label="Model / voice" list="deepgram-models" value={s.model} spellCheck={false}
                        onChange={ev => update({ model: ev.target.value })} />
                      <ChevronDown size={14} />
                    </span>
                    <datalist id="deepgram-models">{DEEPGRAM_MODELS.map(m => <option key={m} value={m} />)}</datalist>
                  </Field>
                  <Field id={f('format')} label="Audio format">
                    <ToggleGroup.Root type="single" className="segmented" aria-label="Audio format" value={s.format}
                      onValueChange={v => { if (v) update({ format: v as ProviderSettings['format'] }); }}>
                      <ToggleGroup.Item value="mp3">MP3</ToggleGroup.Item>
                      <ToggleGroup.Item value="wav">WAV · 24 kHz</ToggleGroup.Item>
                    </ToggleGroup.Root>
                  </Field>
                </div>
                {tagField(s.tagMode === 'strip'
                  ? "Deepgram reads tags aloud, so they're stripped before sending."
                  : 'Deepgram reads tags aloud. Choose “Remove all tags” to strip them.')}
              </div>
            )}

            {selfHosted && (
              <>
                <div className="section section-rule">
                  <div className="overline">Request</div>
                  <div className="pair">
                    <Field id={f('authType')} label="Send key as">
                      <SelectField className="select-mono" value={s.authType} ariaLabel="Send key as" options={AUTH_TYPES}
                        onValueChange={v => update({ authType: v as ProviderSettings['authType'] })} />
                    </Field>
                    {tagField()}
                  </div>
                  <Field id={f('body')} label="Request body"
                    action={(
                      <button type="button" className="btn-link btn-link-sm" onClick={() => update({ bodyTemplate: DEFAULT_BODY })}>
                        <RotateCcw size={13} />Reset
                      </button>
                    )}
                    hint={<><code>{'{{text}}'}</code> becomes the sentence. <code>"seed": -1</code> skips the cache.</>}>
                    <div className="code-box">
                      <pre aria-hidden>{Array.from({ length: bodyLines }, (_, i) => i + 1).join('\n')}</pre>
                      <textarea aria-label="Request body (JSON)" rows={bodyLines} wrap="off" spellCheck={false} value={s.bodyTemplate}
                        onChange={ev => update({ bodyTemplate: ev.target.value })} />
                    </div>
                  </Field>
                </div>
                <Collapsible.Root open={adv} onOpenChange={setAdv}>
                  <Collapsible.Trigger className="collapsible-trigger">
                    {adv ? <ChevronDown size={15} /> : <ChevronRight size={15} />}Advanced
                    <span className="grow" />
                    <span className="adv-summary">{advSummary}</span>
                  </Collapsible.Trigger>
                  <Collapsible.Content forceMount className="collapsible-content">
                    <Field id={f('audioField')} label="Audio field in response" title="Leave blank to auto-detect. Example: data.audio">
                      <input className="input mono-input" aria-label="Audio field in response" value={s.audioField} placeholder="auto-detect"
                        onChange={ev => update({ audioField: ev.target.value })} />
                    </Field>
                    <Field id={f('pcmRate')} label="Raw PCM sample rate">
                      <UnitBox unit="Hz">
                        <input type="number" aria-label="Raw PCM sample rate in hertz" min={8000} value={s.pcmRate} placeholder="24000"
                          onChange={ev => update({ pcmRate: ev.target.value })} />
                      </UnitBox>
                    </Field>
                    <Field id={f('timeout')} label="Timeout">
                      <UnitBox unit="sec">
                        <input type="number" aria-label="Timeout in seconds" min={5} value={s.timeout}
                          onChange={ev => update({ timeout: ev.target.value })} />
                      </UnitBox>
                    </Field>
                    <div id={f('insecure')} className="span-all">
                      <CheckboxField checked={s.insecure} onCheckedChange={v => update({ insecure: v })}>
                        Skip TLS certificate check <span className="muted">(self-signed only)</span>
                      </CheckboxField>
                    </div>
                  </Collapsible.Content>
                </Collapsible.Root>
              </>
            )}
          </div>
        </section>
      )}
    </div>
  );
}
