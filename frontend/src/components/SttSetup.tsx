import { Ear } from 'lucide-react';
import { fmtAgo, fmtMs } from '../api';
import { CheckboxField, Field, Ledger, SecretInput, SelectField } from '../ui';
import type { EnvInfo, Health, Settings, SttSettings } from '../types';

export const STT_RATES = [{ value: '16000', label: '16 kHz' }, { value: '8000', label: '8 kHz' }, { value: '24000', label: '24 kHz' }];

/** Checks our own STT: opens one session as a call would, without sending audio. */
export async function testStt(stt: SttSettings): Promise<Health> {
  const at = Date.now();
  try {
    const res = await fetch('/api/stt/test', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ url: stt.url.trim(), apiKey: stt.apiKey.trim(), model: stt.model.trim(), rate: Number(stt.rate), insecure: stt.insecure }),
    });
    if (!res.headers.get('Content-Type')?.includes('json')) {
      return { ok: false, at, error: 'The running server is an older version. Close the app and start it again with start.bat.' };
    }
    const data = await res.json();
    return data.ok ? { ok: true, at, ms: data.ms } : { ok: false, at, error: data.error || `HTTP ${res.status}` };
  } catch (e) {
    return { ok: false, at, error: `Server not reachable (${(e as Error).message})` };
  }
}

/** A connection test's result, as on every Providers row. */
export function HealthStatus({ health, testing }: { health?: Health; testing: boolean }) {
  if (testing) return <Ledger tone="run">Testing</Ledger>;
  if (!health) return <Ledger tone="dorm">Not tested</Ledger>;
  return health.ok ? <Ledger tone="ok">Connected</Ledger> : <Ledger tone="err" title={health.error}>Failed</Ledger>;
}

/** The Providers page's panel for our own speech-to-text: where it is, its key and its model. */
export function SttSetup({ settings, update, env, health, testing, now, onTest }: {
  settings: Settings;
  update: (patch: Partial<SttSettings>) => void;
  env: EnvInfo;
  health?: Health;
  testing: boolean;
  now: number;
  onTest: () => void;
}) {
  const stt = settings.stt;
  const e = env.stt;
  return (
    <section className="card provider-detail" id="f-stt-card">
      <div className="provider-head">
        <div className="provider-head-main">
          <div className="provider-name"><h2>Own STT</h2><span className="kind-tag">Speech-to-text</span></div>
          <div className="provider-status">
            <HealthStatus health={health} testing={testing} />
            {health && !testing && (
              <>
                {health.ok && <span className="mono">{fmtMs(health.ms!)}</span>}
                <span>· tested {fmtAgo(health.at, now)}</span>
              </>
            )}
          </div>
        </div>
        <span className="grow" />
        <button type="button" id="f-stt-test" className="btn btn-md" disabled={testing} onClick={onTest}>
          <Ear size={15} />{testing ? 'Testing…' : 'Test connection'}
        </button>
      </div>

      {health && !health.ok && !testing && (
        <div className="provider-error">
          <div className="error-box"><b>{health.error}</b></div>
        </div>
      )}

      <div className="provider-body">
        <div className="section section-rule">
          <div className="overline">Connection</div>
          <Field id="f-stt-url" label="Address" hint="The live app's realtime address.">
            <input className="input mono-input" aria-label="Own STT address" value={stt.url} spellCheck={false}
              onChange={ev => update({ url: ev.target.value })}
              placeholder={e?.url ? `${e.url} (from .env)` : 'wss://<host>:9001/v1/audio/transcriptions/realtime'} />
          </Field>
          <Field id="f-stt-key" label="API key" hint="Sent as Authorization: Bearer.">
            <SecretInput value={stt.apiKey} onChange={v => update({ apiKey: v })}
              placeholder={e?.apiKey ? `Using ${e.keyVar} from .env` : 'Own STT API key'} />
          </Field>
        </div>
        <div className="section">
          <div className="overline">Speech</div>
          <div className="pair">
            <Field id="f-stt-model" label="Model">
              <input className="input mono-input" aria-label="Own STT model" value={stt.model} spellCheck={false}
                onChange={ev => update({ model: ev.target.value })} placeholder={e?.model || 'nemotron-en'} />
            </Field>
            <Field id="f-stt-rate" label="Audio sent" hint="Live app: 16 kHz." title="VOICE_CUSTOM_STT_SAMPLE_RATE in the live app">
              <SelectField className="select-mono" value={stt.rate} ariaLabel="Audio sent to own STT" options={STT_RATES}
                onValueChange={v => update({ rate: v as SttSettings['rate'] })} />
            </Field>
          </div>
          <div id="f-stt-insecure">
            <CheckboxField checked={stt.insecure} onCheckedChange={v => update({ insecure: v })}>
              Skip TLS certificate check <span className="muted">(self-signed only)</span>
            </CheckboxField>
          </div>
        </div>
      </div>
    </section>
  );
}
