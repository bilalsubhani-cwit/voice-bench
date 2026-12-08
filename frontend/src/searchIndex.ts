import {
  AudioLines, BrainCircuit, Braces, Download, Ear, Folder, Gauge, GitFork, Headset, Hourglass, KeyRound, Link, ListChecks, MessagesSquare, Mic, MicOff, Phone, PhoneCall, Play, Plus,
  SlidersHorizontal, Sun, Tags, TextCursorInput, TextQuote, Timer, Volume2, Zap, type LucideIcon,
} from 'lucide-react';
import { PROVIDERS } from './providers';
import type { SearchItem } from './components/CommandPalette';

/** Everything ⌘K can jump to. The first nine show before you type anything. */
export function buildSearchIndex(): SearchItem[] {
  const items: SearchItem[] = [];
  const add = (tab: string, where: string) => (id: string, label: string, icon: LucideIcon, keywords = '') =>
    items.push({ id, label, where, tab, icon, keywords });
  const provider = (p: (typeof PROVIDERS)[number], advanced = false) => (field: string, label: string, icon: LucideIcon, keywords = '') =>
    items.push({
      id: `f-${p.id}-${field}`, label: `${p.name} · ${label}`, where: advanced ? 'Providers › Advanced' : 'Providers',
      tab: 'providers', icon, provider: p.id, keywords,
    });

  const cloud = PROVIDERS.filter(p => !p.selfHosted);
  const selfHosted = PROVIDERS.filter(p => p.selfHosted);
  const pg = add('playground', 'Playground');
  const suite = add('suite', 'Test suite');
  const load = add('load', 'Load test');
  const calls = add('calls', 'Call simulation');
  const stt = add('stt', 'STT simulation');
  const full = add('full', 'Full call simulation');

  for (const p of selfHosted) {
    provider(p)('url', 'URL', Link, 'endpoint address server');
    provider(p)('apiKey', 'API key', KeyRound, 'token secret credential');
    provider(p)('body', 'Request body (JSON)', Braces, 'template seed voice model hannah');
    provider(p, true)('timeout', 'Timeout', Timer, 'seconds');
  }
  for (const p of cloud) {
    provider(p)('model', 'Model / voice', Mic, 'aura');
    provider(p)('tagMode', 'Emotion tags', Tags, 'tag mode strip style');
  }
  add('providers', 'Providers')('f-provider-test', 'Test connection', Volume2, `check ping ${PROVIDERS.map(p => p.name).join(' ')}`);
  pg('f-pg-text', 'Text to speak', TextCursorInput, 'editor sentence');
  pg('f-pg-sample', 'Load a sample sentence', TextQuote);

  pg('f-pg-generate', 'Generate', Play, 'speak synthesize');
  pg('f-pg-palette', 'Style & pause tags', Tags, 'chips emotion speed sounds');
  suite('f-suite-run', 'Run selected test cases', ListChecks);
  suite('f-suite-export', 'Export results (CSV / JSON)', Download, 'download');
  suite('f-suite-concurrency', 'Parallel requests', GitFork, 'concurrency');
  suite('f-suite-filter', 'Category filter', Folder);
  suite('f-suite-search', 'Filter cases', ListChecks, 'search find');
  suite('f-suite-add', 'Add your own test case', Plus, 'custom new');
  suite('f-suite-table', 'Test cases table', ListChecks, 'verdict pass fail rating');
  for (const p of PROVIDERS) {
    load(`f-lt-${p.id}-rps`, `${p.name} requests per second`, Gauge, 'rps rate');
    load(`f-lt-${p.id}-total`, `${p.name} total requests`, Gauge, 'count');
    load(`f-lt-${p.id}-on`, `Include ${p.name} in load test`, Zap);
  }
  load('f-lt-start', 'Start load test', Zap, 'run concurrent');
  load('f-lt-category', 'Sentences used', TextQuote, 'category');
  load('f-lt-export', 'Export load-test report', Download, 'json download');
  calls('f-sim-barge', 'Barge-in', MicOff, 'interrupt cancel clear');
  calls('f-sim-wait', 'Longest acceptable wait', Hourglass, 'latency first audio ttfa ms');
  calls('f-sim-single', 'One-call check', Phone, '100 lines single late timeline flush admin');
  calls('f-sim-start', 'Start call simulation', Play, 'run streaming');
  stt('f-stt-start', 'Start STT simulation', Ear, 'speech to text transcription asr load test run');
  const ownStt = (id: string, label: string, icon: LucideIcon, keywords: string) =>
    items.push({ id, label: `Own STT · ${label}`, where: 'Providers', tab: 'providers', icon, provider: 'stt', keywords });
  ownStt('f-stt-url', 'Address', Link, 'speech to text url realtime nemotron server');
  ownStt('f-stt-key', 'API key', KeyRound, 'speech to text token secret');
  ownStt('f-stt-model', 'Model', Mic, 'speech to text nemotron');
  ownStt('f-stt-test', 'Test connection', Ear, 'speech to text check health');
  stt('f-stt-deepgram', 'Deepgram STT', Ear, 'nova listen speech to text');
  stt('f-stt-voice', 'Caller voice', Volume2, 'caller lines speech to text');
  stt('f-stt-reply', 'Longest acceptable reply (STT)', Hourglass, 'final words latency commit');
  stt('f-stt-wer', 'Most words wrong (STT)', TextQuote, 'word error rate wer accuracy');
  full('f-full-start', 'Start full call simulation', Headset, 'voice speech to text together both gpu shared capacity tts stt');
  full('f-full-thinking', 'Thinking time (full call)', Hourglass, 'llm delay reply');
  full('f-full-wait', 'Longest caller wait', Timer, 'full call wait latency');
  const llmLoad = add('llm', 'LLM load test');
  const convo = add('convo', 'LLM call simulation');
  llmLoad('f-llmload-start', 'Start LLM load test', BrainCircuit, 'language model self-hosted vllm ollama questions tokens speed first word ttft');
  llmLoad('f-llmload-first', 'First word within (LLM)', Hourglass, 'ttft latency time to first token');
  llmLoad('f-llmload-tokens', 'Longest answer (LLM)', TextQuote, 'max tokens');
  llmLoad('f-llmload-system', 'System prompt (LLM load test)', TextQuote, 'instructions');
  convo('f-convo-start', 'Start LLM call simulation', MessagesSquare, 'two llms talk conversation script agent caller whole call flow');
  convo('f-convo-agent-script', 'Agent script', TextQuote, 'llm prompt bot');
  convo('f-convo-caller-script', 'Caller script', TextQuote, 'llm prompt person');
  convo('f-convo-wait', 'Longest acceptable wait (LLM calls)', Hourglass, 'latency');
  add('providers', 'Providers')('f-llm-add', 'Add LLM', Plus, 'language model self-hosted openai compatible vllm ollama custom');
  for (const p of PROVIDERS) calls(`f-sim-${p.id}-steps`, `${p.name} simultaneous calls`, PhoneCall, 'steps concurrent capacity');
  calls('f-sim-protocol', 'Connection (Asterisk / LiveKit)', Link, 'websocket streaming sessions speak protocol');
  calls('f-sim-voices', 'Chatterbox voices', Mic, 'different voice all 10 sarah hannah nora riley skye grant michael finn adam george');
  calls('f-sim-length', 'Call length', Timer, 'duration seconds');
  calls('f-sim-talk', 'Agent talk time', Mic, '70 percent share');
  calls('f-sim-good', 'Good lines needed', ListChecks, 'pass percent');
  calls('f-sim-ramp', 'Ramp-up per step', Timer);
  calls('f-sim-hold', 'Measuring time per step', Timer, 'hold duration');
  calls('f-sim-fresh', 'Fresh audio for every line', AudioLines, 'seed cache');
  calls('f-sim-short', 'Start replies with a short sentence', TextQuote, 'first sentence characters');
  calls('f-sim-live', 'Match live app', PhoneCall, 'http ringing answered fillers linear16 24 khz deepgram fallback realistic');
  calls('f-sim-export', 'Export call-simulation report', Download, 'json download');

  // Everything else on the Providers page.
  for (const p of PROVIDERS) provider(p)('enabled', 'Enabled', SlidersHorizontal, 'on off toggle');
  for (const p of cloud) {
    provider(p)('url', 'URL', Link, 'endpoint address server');
    provider(p)('apiKey', 'API key', KeyRound, 'token secret credential');
    provider(p)('format', 'Audio format', AudioLines, 'mp3 wav');
  }
  for (const p of selfHosted) {
    provider(p)('tagMode', 'Emotion tags', Tags, 'tag mode strip style');
    provider(p)('authType', 'Send key as', KeyRound, 'auth header bearer x-api-key');
    provider(p, true)('audioField', 'Audio field in response', Braces, 'base64 json');
    provider(p, true)('pcmRate', 'Raw PCM sample rate', AudioLines, 'hz');
    provider(p, true)('insecure', 'Skip TLS certificate check', SlidersHorizontal, 'ssl self-signed');
  }
  add('', 'Sidebar')('f-theme', 'Theme', Sun, 'light dark system appearance');
  return items;
}
