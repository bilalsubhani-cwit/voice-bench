# Full call simulation Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A "Full call simulation" page where each simulated call has the bot speak (TTS) and the caller answer (STT) in turn, measuring how long the caller waits for the bot, step by step.

**Architecture:** The TTS call simulation's `SimPhase` runs the calls, steps, ramp and hold unchanged. A `fullSide` attached to it opens an STT connection per call and runs the STT simulation's streaming loop (`sttPhase.talk`) beside the bot, linked by a `botLink` (bot finished → caller answers; caller's words ready → bot replies). Turn results go into `simStep.full`. A `FullSim` wraps it: makes the caller clips first (as `SttSim`), runs, writes a plain summary and a `_fullcall.json` report.

**Tech Stack:** Go (`net/http`, `coder/websocket`), React 19 + TS + Vite, radix-ui, lucide-react.

**Spec:** `docs/superpowers/specs/2026-12-04-full-call-simulation-design.md`

## Global Constraints

- Defaults: steps `10, 25, 50, 75`; thinking 0 ms; caller-wait limit 1200 ms (+ thinking); good turns 95%; words wrong 15%; call 60–180 s; ramp 30 s; measuring 300 s; stop on first fail on.
- Caller answers 0.3–0.8 s after the bot's line ends; commit after Own STT "asks after" (STT page, default 300 ms); missing final at 1.5 s.
- TTS is the self-hosted Chatterbox provider set as on the Call simulation page (protocol, voices, Match live app). In full mode: no barge-in; replies after a caller turn always go through the call's connection (greetings may still go over HTTP in live mode).
- STT is Own STT from Setup → Providers. No Deepgram on this page.
- Blame limits: STT reply vs the STT page's "Longest acceptable reply"; TTS first audio vs the Call simulation's first-audio limit.
- Only one test at a time (`busyLocked`). Keys only in headers, never in reports.
- Plain, short wording for layperson readers.

## Review Focus

- A call ending (deadline, stop, drop) while a caller turn waits for the bot's reply must release the step's pending count, or the step never finishes. → test: stop mid-run finishes.
- STT refuses the call (401/503): counted as a failed call with an "Speech-to-text:" error, TTS connection closed. → test.
- STT never sends a final: bot still answers after 1.5 s; turn counted "no final". → test.
- Caller clips fail to make (TTS 401): run ends with the prep error shown, no steps run. → covered by shared clip code (`TestSttPrepFailure`).
- Thinking time raises the caller-wait limit by the same amount. → asserted in the run test.

---

### Task 1: STT loop can follow a bot

**Files:** Modify `backend/sttsim.go` (`talk`), Create `backend/fullcall.go` (`botLink`, `callerTurn`).

**Interfaces — Produces:**
- `type botLink struct { answer chan time.Time; ready chan callerTurn }`, `newBotLink() *botLink` (buffers 1 and 4).
- `type callerTurn struct { said, voice, heard, problem string; started, stopped, asked, finalAt time.Time; missed bool }`
- `func (p *sttPhase) talk(ctx, conn *sttConn, id int64, hangUp time.Time, bot *botLink) string` — `bot == nil` is the STT page unchanged. With a bot: a caller line starts 0.3–0.8 s after a time arrives on `answer`; each turn is sent once on `ready` when its final arrives, when it is missed (1.5 s, heard = partial), or when it fails; nothing is recorded in sttPhase steps.

- [ ] Existing STT tests still pass: `go test -run 'TestOwnSTT|TestDeepgram|TestSttSim' .`

### Task 2: Full calls on SimPhase

**Files:** Modify `backend/callsim.go` (`SimPhase.full`, `talk`, `converse`, `run` verdict/window hooks, `SimStepSnapshot.Full`), extend `backend/fullcall.go`, Test `backend/fullcall_test.go`.

**Interfaces — Produces:**
- `type FullOptions struct { ThinkingMs, MaxWaitMs, GoodPct, MaxWerPct, CommitMs, SttMaxReplyMs float64 }` (json camelCase) with `validate() error`; `limit() time.Duration` = MaxWaitMs + ThinkingMs.
- `type fullSide struct { stt *sttPhase; opts FullOptions; ... problems []FullTurn }`; `SimPhase.full *fullSide`.
- `simStep.full *fullStats`; `FullStepSnapshot { Turns, Good, Slow, Gappy, NoFinal, Failed int; WaitMs, SttReplyMs map[string]int64; WordErrPct, UploadMbps *float64 }`.
- `FullTurn { At string; Calls int; Call int64; Voice, Result, Problem string; WaitMs, SttReplyMs, TtsFirstMs *int64; WordErrs, Words int; Said, Heard string }`; Result ∈ failed, no final, slow, gaps, good.
- Good turn: no problem, final in time, wait ≤ limit, no gaps. Step verdict in full mode: good% ≥ GoodPct; (failed+noFinal) ≤ 1%; words wrong ≤ MaxWerPct; failed calls ≤ 1%; calls open on average ≥ 95% of the step.

- [ ] `TestFullCallTurns`: fake TTS (from callsim_test) + `fakeSTT{delay: 100ms}`, 2 calls, short hold → turns > 0, all good, wait p50 ≈ commit + 100 ms + TTS first (within 300 ms), words right 100%.
- [ ] `TestFullCallSttRefused`: `fakeSTT{refuse: 503}` → step failed, callsFailed > 0, error contains "Speech-to-text".
- [ ] `TestFullCallNoFinal`: `fakeSTT{noFinal: true}` → NoFinal == Turns, bot keeps speaking (lines > turns).

### Task 3: FullSim run, summary, HTTP

**Files:** extend `backend/fullcall.go`, Create `backend/fullsummary.go`, Modify `backend/main.go` (App.full, routes, busyLocked).

**Interfaces — Produces:** `POST /api/fullcall/start` body `{ sim: simRequest (one chatterbox phase), full: FullOptions, stt: SttTarget, voice: CallerVoice, lines: []string }`; `GET /api/fullcall/status` → `FullSnapshot { SimSnapshot; prep?; stt {host, model, rate}; full FullOptions; summary []string }`; `GET /api/fullcall/turns` → `{turns: FullTurn[]}`; `POST /api/fullcall/stop`. Report `outputs/loadtests/<ts>_fullcall.json` with `turnsToCheck`.
- `fullSummary(ph SimPhaseSnapshot, f FullOptions, ttsLimitMs float64) []string`.

- [ ] `TestFullSimRunsAndReports`: start via handler against fakes, wait done, report file exists, summary non-empty, busy lock refuses a second start.

### Task 4: Page

**Files:** Create `frontend/src/components/FullCallTab.tsx`; Modify `types.ts` (FullSettings, Full* snapshots), `providers.ts` (FULL_DEFAULTS), `storage.ts` (merge), `App.tsx` (page `full`, icon `Headset`), `components/CallSimTab.tsx` (export `chatterboxPhase(settings, cases, shortOpeners, shortReplies)` used by both), `components/SttSimTab.tsx` (export `Ladder`), `searchIndex.ts`, `styles.css` if needed, `README.md`.

- [ ] `npx tsc --noEmit -p .` clean; page checked in the test copy against the fake servers (light, dark, narrow).
