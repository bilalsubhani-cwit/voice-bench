import type { ConvoSettings, FullSettings, LlmConfig, LlmLoadSettings, LoadRow, ProviderId, ProviderSettings, Settings, SimSettings, SttSettings, TagMode } from './types';

// Ids must match providerNames in backend/providers.go. Load tests run in this order.
export const PROVIDERS: { id: ProviderId; name: string; selfHosted: boolean }[] = [
  { id: 'deepgram', name: 'Deepgram', selfHosted: false },
  { id: 'chatterbox', name: 'Chatterbox Nano', selfHosted: true },
];
export const PROVIDER_IDS = PROVIDERS.map(p => p.id);
export const providerName = (id: ProviderId) => PROVIDERS.find(p => p.id === id)?.name ?? id;

export const CHATTERBOX_URL = 'https://tts.gpu.cwit.dev:8444/v1/audio/speech';

export const DEFAULT_BODY = `{
  "model": "tts",
  "input": "{{text}}",
  "voice": "hannah",
  "response_format": "wav",
  "seed": -1
}`;

/** Every voice in the Chatterbox guide. Older names such as eric only point to one of these. */
export const CHATTERBOX_VOICES = ['sarah', 'hannah', 'nora', 'riley', 'skye', 'grant', 'michael', 'finn', 'adam', 'george'];

export const TAG_MODES: { value: TagMode; label: string }[] = [
  { value: 'asis', label: 'As written' },
  { value: 'lower', label: 'Sound tags lowercase: [laughs]' },
  { value: 'paren', label: 'Sound tags as (laughs)' },
  { value: 'angle', label: 'Sound tags as <laughs>' },
  { value: 'strip', label: 'Remove all tags' },
];

export const AUTH_TYPES = [
  { value: 'bearer', label: 'Authorization: Bearer' },
  { value: 'token', label: 'Authorization: Token' },
  { value: 'x-api-key', label: 'X-API-Key header' },
  { value: 'raw', label: 'Authorization: <key>' },
];

export const DEEPGRAM_MODELS = [
  'aura-2-thalia-en', 'aura-2-andromeda-en', 'aura-2-helena-en', 'aura-2-asteria-en', 'aura-2-luna-en',
  'aura-2-apollo-en', 'aura-2-arcas-en', 'aura-2-aries-en', 'aura-2-orion-en', 'aura-2-zeus-en',
];

const LOAD_DEFAULTS: Record<ProviderId, LoadRow> = {
  deepgram: { on: true, rps: '5', total: '500' },
  chatterbox: { on: true, rps: '500', total: '500' },
};

export const SIM_DEFAULTS: SimSettings = {
  on: { deepgram: false, chatterbox: true }, // Deepgram is billed, so it is opt-in
  steps: { deepgram: '1, 5', chatterbox: '1, 10, 25, 50, 100, 200' },
  protocol: 'sessions',
  voices: CHATTERBOX_VOICES,
  minCall: '30',
  maxCall: '60',
  talk: '70',
  barge: '10',
  maxWait: '500',
  good: '95',
  ramp: '20',
  hold: '60',
  fresh: true,
  shortStart: true,
  stopOnFail: true,
  liveApp: false,
  liveRate: '8000', // our live ENGINE_MEDIA_FORMAT is slin
  // Starting guesses, not measured. Set them from real calls.
  ring: '15',
  answered: '50',
  fillers: '3',
  http: '10',
};

// The live app's own STT timings (voice/stt_realtime.py and stt_finalize.py on feat/stt_model).
export const FULL_DEFAULTS: FullSettings = {
  steps: '10, 25, 50, 75',
  thinkingMs: '0', // stands in for the LLM
  maxWait: '1200',
  good: '95',
  maxWer: '15',
  minCall: '60',
  maxCall: '180',
  ramp: '30',
  hold: '300',
  stopOnFail: true,
};

export const STT_DEFAULTS: SttSettings = {
  ownOn: true,
  url: '',
  apiKey: '',
  model: 'nemotron-en',
  rate: '16000', // VOICE_CUSTOM_STT_SAMPLE_RATE
  insecure: false,
  ownSteps: '10, 25, 50, 75, 100',
  deepgramOn: false, // billed, so it is opt-in
  deepgramModel: 'nova-3',
  deepgramSteps: '1, 5',
  voice: 'chatterbox',
  minCall: '60',
  maxCall: '180',
  commitMs: '300', // VOICE_CUSTOM_STT_ENDPOINTING_MS
  finalizeMs: '800', // VAD 0.7 s + the 100 ms nudge; also DEEPGRAM_ENDPOINTING_MS
  maxReply: '500',
  good: '99',
  maxWer: '15',
  ramp: '30',
  hold: '300',
  stopOnFail: true,
};

/** A new LLM on the Providers page. */
export const newLlm = (id: string, name: string): LlmConfig => ({ id, name, url: '', apiKey: '', model: '', insecure: false });

export const LLM_LOAD_DEFAULTS: LlmLoadSettings = {
  llm: 'llm-1',
  steps: '1, 5, 10, 25',
  maxTokens: '300',
  temperature: '0.7',
  maxFirst: '800',
  good: '95',
  system: 'You are a helpful assistant. Keep answers short.',
  ramp: '10',
  hold: '120',
  stopOnFail: true,
};

export const AGENT_SCRIPT = `You are Sarah from Bright Dental, calling to remind the person of their dental check-up tomorrow at 3 pm and to confirm they can come.
Be friendly and brief. If they can't come, offer Thursday at 10 am or Friday at 2 pm, and confirm the new time.
Don't give medical advice. Once the appointment is settled, thank them and say goodbye.`;

export const CALLER_SCRIPT = `You are Alex. Your phone rang and you answered it. You have a dentist appointment tomorrow, but you might have to work late.
Talk like a real person on the phone: short, casual sentences. Ask one or two questions before you decide.
In the end you move the appointment to Thursday morning.`;

export const CONVO_DEFAULTS: ConvoSettings = {
  agentLlm: 'llm-1',
  callerLlm: 'llm-1',
  agentScript: AGENT_SCRIPT,
  callerScript: CALLER_SCRIPT,
  agentVoice: 'sarah',
  callerVoice: 'grant',
  steps: '1, 5, 10, 25',
  maxLines: '12',
  maxTokens: '120',
  maxWait: '3000',
  good: '90',
  maxWer: '15',
  ramp: '30',
  hold: '300',
  stopOnFail: true,
};

export function defaultProvider(id: ProviderId): ProviderSettings {
  return {
    enabled: true,
    url: id === 'chatterbox' ? CHATTERBOX_URL : '',
    apiKey: '',
    model: 'aura-2-thalia-en',
    format: 'mp3',
    authType: 'bearer',
    bodyTemplate: DEFAULT_BODY,
    audioField: '',
    pcmRate: '',
    timeout: '120',
    insecure: false,
    // Deepgram doesn't understand [[style]] tags and would read them aloud.
    tagMode: id === 'deepgram' ? 'strip' : 'asis',
  };
}

export function defaultSettings(): Settings {
  return {
    providers: { deepgram: defaultProvider('deepgram'), chatterbox: defaultProvider('chatterbox') },
    suiteConcurrency: '2',
    load: { ...LOAD_DEFAULTS },
    sim: SIM_DEFAULTS,
    stt: STT_DEFAULTS,
    full: FULL_DEFAULTS,
    llms: [newLlm('llm-1', 'My LLM')],
    llmLoad: LLM_LOAD_DEFAULTS,
    convo: CONVO_DEFAULTS,
  };
}

/** The config object the Go server expects for one provider. */
export function providerConfig(id: ProviderId, s: ProviderSettings) {
  if (id === 'deepgram') return { url: s.url.trim(), apiKey: s.apiKey.trim(), model: s.model.trim(), format: s.format };
  return {
    url: s.url.trim(),
    apiKey: s.apiKey.trim(),
    authType: s.authType,
    bodyTemplate: s.bodyTemplate,
    audioField: s.audioField.trim(),
    pcmRate: s.pcmRate.trim(),
    timeout: s.timeout.trim(),
    insecure: s.insecure,
  };
}
