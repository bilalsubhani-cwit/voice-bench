export type ProviderId = 'deepgram' | 'chatterbox';
/** What the Providers page shows: a voice, or our own speech-to-text. */
export type SetupPage = ProviderId | 'stt' | `llm:${string}`;
export type TagMode = 'asis' | 'lower' | 'paren' | 'angle' | 'strip';
export type Verdict = 'pass' | 'partial' | 'fail';

export interface ProviderSettings {
  enabled: boolean;
  url: string;
  apiKey: string;
  model: string; // Deepgram only
  format: 'mp3' | 'wav'; // Deepgram only
  authType: 'bearer' | 'token' | 'x-api-key' | 'raw'; // self-hosted only
  bodyTemplate: string; // self-hosted only
  audioField: string;
  pcmRate: string;
  timeout: string;
  insecure: boolean;
  tagMode: TagMode;
}

export interface LoadRow {
  on: boolean;
  rps: string;
  total: string;
}

/** Call-simulation form values (kept as strings, like the other number inputs). */
export interface SimSettings {
  on: Record<ProviderId, boolean>;
  steps: Record<ProviderId, string>; // e.g. "1, 10, 25"
  protocol: 'sessions' | 'deepgram'; // how Chatterbox calls connect
  voices: string[]; // Chatterbox voices that calls take in turn; empty = the voice on the Providers page
  minCall: string;
  maxCall: string;
  talk: string;
  barge: string;
  maxWait: string;
  good: string;
  ramp: string;
  hold: string;
  fresh: boolean;
  shortStart: boolean; // replies that open with a short sentence
  stopOnFail: boolean;
  liveApp: boolean; // Chatterbox calls connect, speak and ask for lines as the live voice app does
  liveRate: string; // Hz; this and the rest apply only with liveApp
  ring: string;
  answered: string;
  fillers: string;
  http: string;
}

export interface Settings {
  providers: Record<ProviderId, ProviderSettings>;
  suiteConcurrency: string;
  load: Record<ProviderId, LoadRow>;
  sim: SimSettings;
  stt: SttSettings;
  full: FullSettings;
  llms: LlmConfig[];
  llmLoad: LlmLoadSettings;
  convo: ConvoSettings;
}

/** One LLM from the Providers page: an OpenAI-compatible server, such as a self-hosted model. */
export interface LlmConfig {
  id: string;
  name: string;
  url: string; // up to /v1, or the full /chat/completions address
  apiKey: string; // optional
  model: string;
  insecure: boolean;
}

/** The LLM load test page. */
export interface LlmLoadSettings {
  llm: string; // an LlmConfig id
  steps: string;
  maxTokens: string;
  temperature: string;
  maxFirst: string;
  good: string;
  system: string;
  ramp: string;
  hold: string;
  stopOnFail: boolean;
}

/** The LLM call simulation page: two LLMs talking through the voice and the speech-to-text. */
export interface ConvoSettings {
  agentLlm: string;
  callerLlm: string;
  agentScript: string;
  callerScript: string;
  agentVoice: string;
  callerVoice: string;
  steps: string;
  maxLines: string;
  maxTokens: string;
  maxWait: string;
  good: string;
  maxWer: string;
  ramp: string;
  hold: string;
  stopOnFail: boolean;
}

/** The full call simulation page. The voice is set as on the Call simulation page, the STT on Providers. */
export interface FullSettings {
  steps: string;
  thinkingMs: string;
  maxWait: string;
  good: string;
  maxWer: string;
  minCall: string;
  maxCall: string;
  ramp: string;
  hold: string;
  stopOnFail: boolean;
}

/** The STT simulation page. Numbers are kept as typed. */
export interface SttSettings {
  ownOn: boolean;
  url: string;
  apiKey: string;
  model: string;
  rate: '8000' | '16000' | '24000';
  insecure: boolean;
  ownSteps: string;
  deepgramOn: boolean; // billed, so off by default
  deepgramModel: string;
  deepgramSteps: string;
  voice: ProviderId; // who speaks the caller's lines
  minCall: string;
  maxCall: string;
  commitMs: string;
  finalizeMs: string;
  maxReply: string;
  good: string;
  maxWer: string;
  ramp: string;
  hold: string;
  stopOnFail: boolean;
}

export interface TestCase {
  id: string;
  category: string;
  text: string;
  custom?: boolean;
}

export interface CasesFile {
  tags: Record<string, string[]>;
  cases: TestCase[];
  callOpeners?: string[]; // call-simulation lines that start with a short sentence
  callReplies?: string[];
  callerLines?: string[]; // what callers say, for the STT simulation
  llmPrompts?: string[]; // questions for the LLM load test
}

export interface SynthResult {
  provider: ProviderId;
  ok: boolean;
  sentText: string;
  at: string;
  model?: string;
  file?: string;
  ttfb?: number;
  total?: number;
  bytes?: number;
  warning?: string;
  error?: string;
  detail?: string;
  verdict?: Verdict | '';
  notes?: string;
}

export type Results = Record<string, Partial<Record<ProviderId, SynthResult>>>;

/** Result of the last connection test. Cleared when the provider's connection settings change. */
export interface Health {
  ok: boolean;
  at: number; // ms since epoch
  ms?: number;
  error?: string;
  detail?: string;
}

export type HealthMap = Partial<Record<ProviderId, Health>>;

export type EnvInfo = Partial<Record<ProviderId, { apiKey: boolean; url: string; keyVar: string }>> & {
  stt?: { apiKey: boolean; url: string; model: string; keyVar: string };
  llm?: { apiKey: boolean; url: string; model: string; keyVar: string };
};

export interface Percentiles {
  p50?: number;
  p90?: number;
  p99?: number;
  max?: number;
  avg?: number;
}

export interface PhaseSnapshot {
  provider: ProviderId;
  name: string;
  status: 'waiting' | 'running' | 'finishing' | 'done' | 'stopped' | 'skipped';
  rps: number;
  total: number;
  sent: number;
  done: number;
  ok: number;
  failed: number;
  inflight: number;
  maxInflight: number;
  elapsedS: number;
  sendRate: number | null;
  throughput: number | null;
  ttfbMs: Percentiles;
  latencyMs: Percentiles;
  bytes: number;
  errors: [string, number][];
}

export interface LoadSnapshot {
  running: boolean;
  stopping?: boolean;
  startedAt?: string;
  finishedAt?: string | null;
  report?: string | null;
  phases: PhaseSnapshot[] | null;
}

/** One voice's share of a step. */
export interface SimVoiceSnapshot {
  voice: string;
  calls: number;
  callsFailed: number;
  lines: number;
  good: number;
  late: number;
  gappy: number;
  linesFailed: number;
  firstMs: Percentiles;
  serverFirstMs: Percentiles;
}

export interface SimStepSnapshot {
  calls: number;
  status: 'waiting' | 'ramping' | 'measuring' | 'finishing' | 'passed' | 'failed' | 'stopped' | 'skipped';
  reasons: string[];
  openAvg: number;
  openPeak: number;
  attempts: number;
  callsFailed: number;
  callsHeard: number;
  callsAffected: number;
  lines: number;
  planned: number; // one-call check only
  good: number;
  late: number;
  gappy: number;
  linesFailed: number;
  cached: number;
  bargeIns: number;
  gapTotalMs: number;
  talkPct: number | null;
  linesPerS: number | null;
  measuredS: number;
  firstMs: Percentiles;
  /** First audio without the network to this PC: what lines are judged on. Missing from older reports. */
  withoutNetworkMs?: Percentiles;
  networkLate?: number; // late only because of the network to this PC, so counted as on time
  gapsBetween?: number; // lines with a gap between sentences
  serverFirstMs: Percentiles;
  connectMs: Percentiles;
  stopMs: Percentiles;
  pingMs: Percentiles;
  voices?: SimVoiceSnapshot[]; // every voice in the run; missing from older servers
  movedCalls?: number; // calls the live app would have moved to Deepgram; missing from older servers
  errors: [string, number][];
  full?: FullStepSnapshot; // full call simulation only
}

export type PercentilesP95 = Percentiles & { p95?: number };

export interface FullStepSnapshot {
  turns: number;
  good: number;
  slow: number;
  gappy: number;
  noFinal: number;
  failed: number;
  waitMs: PercentilesP95;
  sttReplyMs: PercentilesP95;
  ttsFirstMs: PercentilesP95;
  wordErrPct: number | null;
  uploadMbps: number | null;
}

export interface FullSnapshot extends SimSnapshot {
  startedAt?: string;
  prep?: { done: number; total: number; error?: string };
  stt: { host: string; model: string; rate: number };
  full: { thinkingMs: number; maxWaitMs: number; goodPct: number; maxWerPct: number; commitMs: number; sttMaxReplyMs: number };
  lines: number;
  voice: string;
  summary: string[];
}

/** A full-call turn worth a look: not good, or with words wrong. */
export interface FullTurn {
  at: string;
  calls: number;
  call: number;
  voice: string;
  result: 'good' | 'slow' | 'gaps' | 'no final' | 'failed';
  problem?: string;
  waitMs: number | null;
  sttReplyMs: number | null;
  ttsFirstMs: number | null;
  wordErrors: number;
  words: number;
  said: string;
  heard: string;
}

export interface SimPhaseSnapshot {
  provider: ProviderId;
  name: string;
  protocol: 'sessions' | 'deepgram';
  voices?: string[]; // missing from older servers
  voiceNote?: string; // why the voices couldn't be checked with the server
  status: 'waiting' | 'running' | 'done' | 'stopped' | 'skipped';
  openNow: number;
  passed: number;
  failedAt: number;
  steps: SimStepSnapshot[];
}

export interface SimSnapshot {
  running: boolean;
  stopping?: boolean;
  finishedAt?: string | null;
  report?: string | null;
  /** Seconds, only while running. upTo: a failed step would end the run sooner. Missing from older servers. */
  timeLeft?: { totalS: number; stepS: number; upTo: boolean };
  options: { maxWaitMs: number; talkPct: number; goodPct: number; singleCall?: boolean; liveApp?: boolean } | null;
  phases: SimPhaseSnapshot[] | null;
}

/** Timeline of one spoken line. Times are UTC. Matches LineTrace in backend/linetrace.go. */
export interface LineTrace {
  calls: number;
  voice: string;
  session: string;
  call: number;
  line: number;
  result: 'ok' | 'late' | 'gaps' | 'failed';
  chars: number;
  spokenChars: number;
  firstSentence: number;
  textSentAt: string;
  flushSentAt: string;
  firstAudioAt: string;
  flushedAt: string;
  waitMs: number | null;
  withoutNetworkMs?: number | null; // waitMs - pingMs: what the line is judged on
  afterFlushMs: number | null;
  serverMs: number | null;
  outsideMs: number | null;
  pingMs: number | null;
  cached: boolean;
  gaps: number;
  gapMs: number;
  gapsBetween?: number; // gaps after the server finished a sentence (segment_done)
  move: string; // why the live app would have moved the call to Deepgram, or ''
  error: string;
  text: string;
}

/* The analysis at the end of a run. Matches backend/analysis.go. Times are UTC. */

export type AnalysisLevel = 'good' | 'info' | 'warn' | 'bad';

export interface SimCount {
  name: string;
  n: number;
}

export interface TimeSlice {
  at: number; // seconds since the step's start
  lines: number;
  bad: number;
  late: number;
  gaps: number;
  failed: number;
  firstMs: Percentiles;
  withoutNetworkMs?: Percentiles; // missing from older reports
  serverMs: Percentiles;
  pingMs: number; // slowest, -1 if none was answered
  lost: number;
  pcMs: number;
}

export interface BadSpell {
  from: string;
  to: string;
  seconds: number;
  lines: number;
  bad: number;
  calls: number;
  voices: number;
  worstGapMs: number;
  slowestMs: number;
  cause: string;
  causes: SimCount[];
}

export interface StepAnalysis {
  calls: number;
  status: SimStepSnapshot['status'];
  from: string;
  measuredS: number;
  lines: number;
  bad: number;
  sliceS: number;
  timeline: TimeSlice[];
  spells: BadSpell[];
  throughout: boolean;
  cause: string;
  causes: SimCount[];
  callCauses: SimCount[];
  trend: { firstMs: number; lastMs: number; change: 'slower' | 'faster' | 'same' } | null;
  waitMs: Percentiles;
  withoutNetworkMs?: Percentiles; // missing from older reports
  serverMs: Percentiles;
  outsideMs: Percentiles;
  pingMs: Percentiles;
  pings: number;
  slowPings: number;
  lostPings: number;
  pcChecked: boolean;
  pcWorstMs: number;
  pcPauses: number;
  moves: SimCount[];
  movedLines: number;
  movedCalls: number;
  slowStops: number;
  incomplete: number;
  groups: { kind: 'length' | 'moment'; name: string; lines: number; good: number; firstMs: Percentiles }[];
  sessionsPeak: number;
  aheadLines: number; // asked for over HTTP
  aheadFailed: number;
  aheadFirstMs: Percentiles;
  aheadCauses: SimCount[];
  saidLive: number;
}

export interface PhaseAnalysis {
  provider: ProviderId;
  level: AnalysisLevel;
  headline: string;
  summary: { level: AnalysisLevel; text: string }[];
  nextSteps: { who: 'you' | 'admin'; text: string }[];
  comfortable: number;
  steps: StepAnalysis[];
  compared: {
    report: string;
    startedAt: string;
    note: string;
    steps: {
      calls: number; goodWas: number; goodNow: number; p50Was: number; p50Now: number; p99Was: number; p99Now: number;
      change: 'better' | 'worse' | 'mixed' | 'same' | 'unsure';
    }[];
  } | null;
}

// ------------------------------------------------------------------- STT simulation (backend/sttsim.go)

export interface SttStepSnapshot {
  calls: number;
  status: SimStepSnapshot['status'];
  reasons: string[];
  openAvg: number;
  openPeak: number;
  attempts: number;
  callsFailed: number;
  turns: number;
  good: number;
  slow: number;
  missing: number;
  failed: number;
  words: number;
  wordErrPct: number | null;
  replyMs: Percentiles & { p95?: number };
  afterMs: Percentiles & { p95?: number };
  partialMs: Percentiles & { p95?: number };
  connectMs: Percentiles & { p95?: number };
  uploadMbps: number | null;
  measuredS: number;
  pcWorstMs: number;
  pcStalls: number;
  errors: [string, number][];
}

export interface SttPhaseSnapshot {
  provider: 'own' | 'deepgram';
  name: string;
  model: string;
  rate: number;
  host: string;
  status: string;
  openNow: number;
  passed: number;
  failedAt: number;
  steps: SttStepSnapshot[];
  summary: string[];
}

export interface SttSnapshot {
  running: boolean;
  stopping: boolean;
  startedAt?: string;
  finishedAt: string | null;
  report: string | null;
  prep?: { done: number; total: number; error?: string };
  timeLeft?: { totalS: number; stepS: number; upTo: boolean };
  options: { maxReplyMs: number; commitMs: number; finalizeMs: number; goodPct: number; maxWerPct: number } | null;
  voice: string;
  lines: number;
  phases: SttPhaseSnapshot[];
}

/** A caller turn worth a look: not good, or with words wrong. */
export interface SttTurn {
  at: string;
  provider: 'own' | 'deepgram';
  calls: number;
  call: number;
  voice: string;
  result: 'good' | 'slow' | 'missing' | 'failed';
  replyMs: number | null;
  afterMs: number | null;
  partialMs: number | null;
  wordErrors: number;
  words: number;
  said: string;
  heard: string;
  problem?: string;
}

type StepStatus = 'waiting' | 'ramping' | 'measuring' | 'finishing' | 'passed' | 'failed' | 'stopped' | 'skipped';
type RunTimeLeft = { totalS: number; stepS: number; upTo: boolean };

export interface LlmStepSnapshot {
  users: number;
  status: StepStatus;
  reasons: string[];
  openAvg: number;
  requests: number;
  good: number;
  slow: number;
  failed: number;
  empty: number;
  cut: number;
  firstMs: PercentilesP95;
  totalMs: PercentilesP95;
  speedP50: number | null; // tokens a second for one person
  speedLow: number | null; // the slowest 1 in 10
  tokensPerS: number | null; // everyone together
  answersPerS: number | null;
  avgIn: number | null;
  avgOut: number | null;
  measuredS: number;
  errors: [string, number][];
}

export interface LlmLoadSnapshot {
  running: boolean;
  stopping: boolean;
  startedAt?: string;
  finishedAt: string | null;
  report: string | null;
  timeLeft?: RunTimeLeft;
  name: string;
  host: string;
  model: string;
  prompts: number;
  status: 'waiting' | 'running' | 'done' | 'stopped' | 'skipped';
  openNow: number;
  passed: number;
  failedAt: number;
  requests: number;
  steps: LlmStepSnapshot[];
  summary: string[];
}

/** One question and its answer. Times are UTC. */
export interface LlmRequestRow {
  at: string;
  users: number;
  user: number;
  result: 'good' | 'slow' | 'empty' | 'failed';
  problem?: string;
  firstMs: number | null;
  totalMs: number | null;
  tokensIn: number;
  tokensOut: number;
  tokPerS: number | null;
  cut: boolean;
  thought: boolean;
  prompt: string;
  answer: string;
}

export interface ConvoStepSnapshot {
  calls: number;
  status: StepStatus;
  reasons: string[];
  openAvg: number;
  callsStarted: number;
  callsFailed: number;
  callsEnded: number;
  goodbyes: number;
  turns: number;
  good: number;
  slow: number;
  noFinal: number;
  failed: number;
  waitMs: PercentilesP95;
  sttMs: PercentilesP95;
  llmFirstMs: PercentilesP95;
  llmMs: PercentilesP95;
  ttsMs: PercentilesP95;
  wordErrPct: number | null;
  measuredS: number;
  errors: [string, number][];
}

/** One line of a call. Times are UTC. */
export interface ConvoLine {
  at: string;
  calls: number;
  call: number;
  line: number;
  speaker: 'agent' | 'caller';
  result: 'good' | 'slow' | 'no final' | 'failed';
  problem?: string;
  waitMs: number | null;
  sttMs: number | null;
  llmFirstMs: number | null;
  llmMs: number | null;
  ttsMs: number | null;
  wordErrors: number;
  words: number;
  said: string;
  heard: string;
}

export interface ConvoCall {
  call: number;
  calls: number;
  started: string;
  ending: string;
  lines: ConvoLine[];
}

export interface ConvoSideInfo { name: string; model: string; host: string; voice: string; script: string }

export interface ConvoSnapshot {
  running: boolean;
  stopping: boolean;
  startedAt?: string;
  finishedAt: string | null;
  report: string | null;
  timeLeft?: RunTimeLeft;
  agent: ConvoSideInfo;
  caller: ConvoSideInfo;
  voiceName: string;
  stt: { host: string; model: string; rate: number };
  status: 'waiting' | 'running' | 'done' | 'stopped' | 'skipped';
  openNow: number;
  passed: number;
  failedAt: number;
  steps: ConvoStepSnapshot[];
  summary: string[];
  callsKept: number;
}
