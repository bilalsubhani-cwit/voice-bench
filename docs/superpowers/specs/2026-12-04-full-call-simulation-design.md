# Full call simulation (TTS + STT together) — design

## Why

On a real call our servers run the voice (TTS, Chatterbox) and the speech-to-text (own STT, nemotron) at the
same time, often on the same GPU. Tested alone, each held 50 calls (2026-12-03 runs). The DevOps STT doc says
STT capacity drops to ~30–60 calls when another job shares the GPU. The only way to know the real number of
calls the servers can carry together is to load both at once, the way a call does. The user reads the results
to decide on capacity and to improve the engines; a layperson must also be able to read them.

## Goal

A new page, **Test → Full call simulation**: "How many calls the voice and speech-to-text can hold together."
Each simulated call is a real back-and-forth (approach chosen by the user, see Approaches):

1. The bot says a line (TTS stream, as the TTS call simulation does).
2. The caller answers with one of the recorded caller lines (STT, as the STT simulation does).
3. The STT returns the words; after an optional "thinking time" the bot says its next line.

The caller's line is open to the STT for the whole call: quiet line noise while the bot talks, as in the live
app, so the STT is loaded all call long.

Headline number per turn: **caller wait** = from the caller's last sound to the bot's first sound.
It is made of: the live app's wait before asking (300 ms) + STT reply + thinking time + TTS first audio.

## Non-goals

- No LLM, no live app backend, no telephony. (Approach 2, rejected for now.)
- No Deepgram in this page: it tests *our* servers sharing load. TTS is the self-hosted Chatterbox provider,
  STT is Own STT, both as set on Setup → Providers.
- No barge-in (caller talking over the bot) in the first version.
- No new caller recordings: reuse the STT simulation's cached caller clips (`outputs/stt_clips`) and its
  caller-voice setting.

## Anti-goals

- Must not get complicated to read: one headline answer, one plain summary, one step table, one list of the
  worst turns. The user has pushed back hard on complexity.
- Must not double-count blame: when a step fails, the summary says which side slowed down (STT or TTS), from
  their own numbers.

## Approaches

1. **Join the two existing simulations (picked).** Each call opens one TTS streaming connection and one STT
   connection, reusing `callsim.go` (speak, connect, line results) and `sttsim.go`/`sttconn.go` (clips,
   streaming, commit, finals, word scoring). Cheap, runs against the dev servers today.
2. **Call the live app as a phone line.** Most real (adds LLM and backend), but costs LLM money per turn,
   touches the shared live app and needs its telephony entry point. Rejected for now.
3. Run the TTS and STT simulations side by side, independently. Rejected by the user: no caller-wait number
   and not how a call behaves.

## How a call runs (decided)

- Dial both connections. If either fails, the call counts as failed (with the error, which side, and the
  server's Retry-After respected as the other pages do).
- Bot first line: an opener from `test_cases.json`, then random lines, as the TTS call simulation does
  (with its "fresh" seed so the server cache can't help).
- The bot's line "plays" for its real audio length (as the TTS simulation already accounts for playback).
  Meanwhile the STT gets line noise in real time, 50 ms pieces.
- After the bot's line ends, a short natural pause (0.3–0.8 s, my call), then the caller's clip streams to the
  STT in real time.
- 300 ms (Own STT "asks after", the same setting as the STT page) after the caller stops, commit.
- When the final words arrive (or the live app's 1.5 s missing-final fallback fires), wait thinking time,
  then ask the TTS for the next bot line. Caller wait is measured to the bot line's first audio.
- Calls last 60–180 s (random), then hang up and a new call starts, as the other pages do.

## Settings on the page

- Steps (calls at once): default `10, 25, 50, 75`.
- Thinking time (ms): default 0. Hint: "Add your LLM's usual time to see the full wait."
- Longest acceptable caller wait (ms): default 1200 (with thinking time 0; the page adds thinking time to the
  limit, my call, so changing thinking time does not fail every step by itself).
- Good turns needed: default 95%.
- Most words wrong: default 15%.
- Call length, ramp-up, measuring time, stop at first failing step: same defaults as the other pages
  (60–180 s, 30 s, 300 s, on).
- Connection details are not on this page: a line shows the TTS and STT in use, with "Change in Providers".

## How the bot talks (my call)

The bot connects and speaks exactly as the **Call simulation page is set**: the same TTS connection type and,
when "Match live app" is ticked there, the same live-app behaviour (HTTP greetings and fillers, share of replies
over HTTP, ringing). No separate setting on this page; the info line names the mode in use. Changed while
building: replies to a caller always go through the call's connection (greetings may still go over HTTP), so
every caller wait is measured the same way; HTTP replies are covered by fillers in the live app, which would
hide the wait.

## A turn (my call, matching the existing pages)

- **Good turn:** caller wait within the limit **and** the bot's line played without gaps (the Call simulation's
  rule) **and** the STT gave its final words in time.
- **TTS error mid-line:** the turn is failed and the call ends as a failed call, as on the Call simulation page.
  It gets no caller wait (left out of the wait percentiles, counted as not good).
- **STT missing final:** the bot still answers after the live app's 1.5 s fallback; the turn counts as
  "no final" and is not good.

## Pass rule per step

Passes when all hold:
- good turns ≥ "good turns needed";
- failed turns + no final ≤ 1% of turns;
- words wrong ≤ the limit;
- failed calls ≤ 1% of calls started.

## Which side slowed down (my call)

Each side is judged against its own page's limit, no new settings: **STT reply** against the STT simulation's
"Longest acceptable reply" (default 500 ms), **TTS first audio** against the Call simulation's first-audio limit
(default 500 ms). The summary names the side whose 95-in-100 went over its own limit (or both), and says how
much each grew since the first step. Gaps in the bot's audio are blamed on the TTS.

## Results (same look as the other simulation pages)

- Answer headline ("Holds 50 calls together. Falls behind at 75.") and ladder.
- Plain summary, including which side slowed down first, how the combined capacity compares with each one
  alone if earlier single runs exist is **not** required (my call: leave out; keep it simple).
- Step table: Turns, Good, Caller wait p50/95/99, STT reply p50/95, TTS first audio p50/95, Bot gaps,
  Words right, No final, Failed calls, Upload.
- Turns to check: worst first (failed, no final, slow, words wrong), with what the caller said and what was
  heard, caller wait and its parts; CSV download.
- Time left while running; report saved as `outputs/loadtests/<date>_<time>_fullcall.json` (no keys).
- Only one test runs at a time (shared lock, as now).

## Left to the builder

Code structure (how the STT streaming loop and the bot loop share a call), file names, exact summary wording,
column widths, tests (fakes for both servers, as the existing tests do), README section.
