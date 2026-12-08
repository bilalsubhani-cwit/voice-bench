# Voice Bench

A local test bench for AI voice calling: the voice (TTS), the speech-to-text (STT) and the LLM. It started as a TTS playground, so the folder still has that name. It compares **Deepgram** and **Chatterbox Nano** (self-hosted) on lines an AI agent speaks during an outbound call, using the service's `[[style: …]]`, `<break>` and sound tags. It can load-test each provider at hundreds of requests per second, and **simulate live phone calls over streaming connections** to find how many calls can run at once. It can also load-test the **speech-to-text** (STT) the same way: our own STT, and Deepgram's. And it can load-test any **LLM** with an OpenAI-compatible address (such as a self-hosted vLLM, Ollama or LM Studio), and run **whole calls between two LLMs** through the voice and the STT.

- **Server:** Go, plus one library for WebSockets (`backend/`)
- **UI:** React + TypeScript, built with Vite, with Radix UI components and Lucide icons (`frontend/`). Fonts load from Google Fonts; offline, the app uses the system fonts

## Start

Requirements: Go 1.23 or newer, and Node 18 or newer.

On Windows, double-click **`start.bat`**. It installs the UI dependencies the first time, builds the UI and the server, and opens http://localhost:8765.

Or by hand:

```
cd frontend
npm install
npm run build
cd ..\backend
go build -o ..\voice-bench.exe .
cd ..
voice-bench.exe               # options: -port 8770  -host 127.0.0.1,192.168.1.89  -no-browser
```

If port 8765 is taken, use `-port 8770` (any free port works).

**Opening it from other computers:** set `HOST=127.0.0.1,192.168.1.89` in `.env`, with this PC's own network address, then restart the app. It opens at both http://localhost:8765 and http://192.168.1.89:8765. If the network address isn't available, the app still starts on `localhost` and shows a warning.

- **There is no login.** Anyone who can reach the address can start or stop tests, open saved files if they know the name, and send requests through this PC. If `.env` has API keys, they can use those too, so don't put keys there while the app is shared.
- **It uses plain HTTP**, so keys typed on another computer cross the network unencrypted.
- Settings and keys are saved in each browser, separately for each address.
- Windows Firewall must allow the app on your network for other computers to open it.

**Working on the UI:** run the server, then `npm run dev` in `frontend/`. Open http://localhost:5173; API calls are forwarded to the Go server.

## Layout

The **sidebar** shows the project name at the top, then the sections:

- **Setup → Providers**: the URL, API key and request settings for each voice, the speech-to-text and each LLM.
- **Test → Playground**: type a line and hear every enabled provider side by side.
- **Test → Test suite**: 61 outbound-call lines, rated Pass / Partial / Fail.
- **Test → Load test**: sends many requests at a fixed rate per provider.
- **Test → Call simulation**: holds live streaming calls open and finds how many the voice can handle.
- **Test → STT simulation**: holds live calls open to the speech-to-text and finds how many it can hear at once.
- **Test → Full call simulation**: runs the voice and the speech-to-text on the same calls, as on a real call, and finds how many calls they can hold together.
- **Test → LLM load test**: many people ask an LLM questions at once; finds how many it can answer before the first word comes too late, and how fast it writes.
- **Test → LLM call simulation**: two LLMs, each with its own script, hold whole calls through the voice and the speech-to-text; finds how many such calls everything carries at once, and lets you read each call.

Below the sections, a card shows a running load test, and **Health** shows each provider's last connection test. A result is cleared when you change that provider's connection settings. At the bottom are **Outputs** (opens the folder) and the light/dark switch. The theme follows your system until you pick one; click the theme you picked again to go back to following the system.

The button at the left of the header collapses the sidebar to icons. On a phone, it opens the sidebar. Each page's own actions, such as **Add case** and **Export JSON**, are on the right of the header.

**Search** (in the sidebar, or **Ctrl+K** / **⌘K**) finds any field in any section, such as "chatterbox timeout", "seed" or "parallel". Press Enter to jump to it: the app switches sections, opens collapsed panels, and focuses and highlights the field.

## Providers

| | Deepgram | Chatterbox Nano |
|---|---|---|
| URL | empty = `https://api.deepgram.com/v1/speak` | already filled in: `https://tts.gpu.cwit.dev:8444/v1/audio/speech` |
| API key | sent as `Authorization: Token …` | Bearer, Token, `X-API-Key` or a raw header |
| Request | model / voice, MP3 or WAV | JSON body template; `{{text}}` becomes the sentence |
| Emotion tags | default **Remove all tags** (Deepgram would read them aloud) | default **As written** |

The default self-hosted body is:

```json
{ "model": "tts", "input": "{{text}}", "voice": "hannah", "response_format": "wav", "seed": -1 }
```

`"seed": -1` forces a fresh generation and bypasses the cache, which is what you want when measuring capacity. **Reset to default** on each card restores this body.

Self-hosted servers can return audio bytes or JSON (base64, a `data:` URI, or a URL to the file). The **Advanced** section sets the JSON field, the raw PCM sample rate, the timeout, and the option to skip the TLS check for self-signed certificates.

Keys typed in the UI stay in this browser's local storage. To keep them out of the browser, copy `.env.example` to `.env` and fill it in. Your Deepgram settings carry over from earlier versions. Saved VoxCPM and Qwen settings and keys are removed.

The TTS admin must allow this computer's public IP on port 8444 and give you a key. The voice in the request body is also used for streaming calls.

**TTFB** is the time to the first audio. It ignores response headers and the WAV header, which a streaming server can send before there is any sound. Reports made before 30 November 2026 timed the headers instead, so don't compare their TTFB with newer ones.

## Tags

```
[[style: apologetic]] I'm sorry about that. <break time="300ms"/> [[style: cheerful]] You're all set now!
```

- A style applies from where it appears to the end of the text. In the palette, click two styles in a row to combine them.
- Styles that suit calls: friendly, warm, cheerful, excited, calm, patient, apologetic, empathetic, reassuring, professional, serious, firm.
- `<break time="300ms"/>` is an exact pause. It replaces `[[pause: 300]]`, which the Chatterbox guide doesn't list.
- `[[speed: 0.9]]` sets the speed, from 0.5 to 2.0. It replaces the "slower" and "faster" styles.
- Sounds: `[chuckle]`, `[laugh]`, `[sigh]`, `[clear throat]`, `[cough]` and others. Spellings such as `(clears throat)` are converted, and unknown cues are removed. The *Gateway checks* test cases cover this.
- **Remove all tags** (the Deepgram default) strips all of these, including `<break>`.

## Load test

- Providers run **one after another**, in the order Deepgram, Chatterbox Nano. The next one starts only when every response from the previous one is back.
- Defaults: Deepgram 5 req/s × 500, Chatterbox Nano 500 req/s × 500. Your Chatterbox key's limits apply, so you may see HTTP 429.
- Requests go out at a fixed rate whether or not earlier ones have answered. To send all requests at once, set the rate above the request count (e.g. 5000 req/s for 500 requests): this puts 500 requests in flight together.
- Results show progress, OK and failed counts, in flight now and at peak, send rate, completed per second, time to first byte (TTFB) and total latency (p50 / p90 / p99 / max), and the most common errors.
- Every run is saved to `outputs/loadtests/<date>_<time>.json`, without API keys. **Stop** waits for requests already in flight and skips the remaining providers.

## Call simulation

This answers "how many live calls can the voice handle?" The load test sends separate requests; this behaves like real calls.

**Each simulated call**
- opens its own WebSocket and receives 8 kHz µ-law audio. Chatterbox can use `/v1/sessions` (Asterisk) or `/v1/speak` (LiveKit). Deepgram uses its own `/v1/speak`.
- opens its connection when the call starts and keeps it open. Connection time is reported separately and is never part of a line's time.
- sends each whole reply as `speak`, then a separate `{"type":"flush"}` straight away (`Speak` and `Flush` on `/v1/speak`). Without a flush, the server can hold back the last sentence. The `speak` message doesn't also contain `"flush": true`, to avoid a second flush.
- uses **one voice from start to finish**. New Chatterbox calls take turns through the selected voices, so different calls use different voices at the same time. All 10 voices in the guide are selected by default. If you select none, every call uses the voice in the request body.
- lasts a random 30-60 seconds. It starts with a greeting, then says replies in random order.
- uses `callOpeners` and `callReplies` from `test_cases.json`, which start with a sentence under 40 characters. Untick *Start replies with a short sentence* to use the test-suite lines instead, so you can compare the two.
- takes turns, so the agent speaks for about 70% of the call. Waiting for the TTS makes the measured share a little lower.
- plays the audio in real time on a virtual phone with a 60 ms buffer. If the audio runs out for more than 20 ms before the next part arrives, that counts as a **gap**. A gap after the server has sent `segment_done` for an earlier part is counted as a gap **between sentences**: the next sentence came after the one before it had finished playing.
- is sometimes interrupted (10% of lines by default), to time how long the server takes to confirm it has stopped.
- is replaced by a new call when it ends, so the number of open calls stays steady.

The number of calls rises step by step. Each step adds its extra calls gradually, then measures. Lines that start during the measurement always count, even if they finish late.

While it runs, **This run** shows about how much time is left, when it should end and, if there are several steps, the time left in the current one. If a failed step would end the run early, it says **Up to**. Refreshing the page doesn't reset it.

**A step passes when all of these are true:**
- At least 95% of lines start within 500 ms and play with no gaps. You can change both numbers. The wait leaves out the network between this PC and the server (the latest ping on the call's connection), because that depends on where the test runs from. The page and the report still show the whole wait as heard on this PC, and say how many lines were late only because of the network.
- No more than 1% of lines fail, and no more than 1% of calls fail to connect or drop. A line also fails if the server warns that some of its speech is missing (`engine_error`, `server_busy`, `too_many_streams`, `engine_starting`, `queue_full`, `text_too_long`, `bad_json` or `unknown_type`), even though `flushed` still arrives. The call goes on.
- At least 95% of the planned calls are open, on average.
- Every selected voice has measured lines. This applies only to steps with at least two calls per voice (20 calls for 10 voices). Smaller steps may not use them all: one call for 3 minutes uses about 5.

**Results by voice**

When a run uses more than one voice, a second table shows each voice at each step: good lines, number of lines and median first audio. Hover over a result for more detail. The **Used** row shows how many voices were measured. The page also warns you about any voice below the *Good lines needed* setting once it has at least 20 lines. The warning alone doesn't fail the step. The report has the same figures, and each line in the line details has a `voice`.

Before the run, the server's voice list (`/v1/voices`) is checked, and the run won't start if it's missing any selected voice. If the list can't be read, the run continues and the page tells you. The results show the voice that was **asked for**. If the server's `ready` event names a different voice, that appears under errors and warnings.

**What this means (the analysis)**

When a run ends, the page explains the result in plain words: what passed, how much room was left, what went wrong, the most likely cause and what to do next. **Engine details** has the figures behind it, with times in UTC to match the server's logs. Both are saved in the report under `analysis`. It uses fixed rules, not AI, and nothing leaves this PC. Reports made before this feature was added have no analysis, because they didn't record every line.

- **Every 10 seconds:** a chart and a table show bad lines, waits, the server's own part of them, pings and pauses of this PC. A line counts where it began.
- **Bad spells:** times when at least 3 lines in 10 seconds, and more than the pass rule allows, were bad. They show up even when the step passes overall. If at least 70% of the step is like that, it counts as bad throughout and not as a spell.
- **Change over time:** typical waits in the first and last third. It needs at least 3 minutes, and 50 lines in each of those thirds.
- **Little room:** the slowest 1% of lines took more than 80% of the longest acceptable wait.
- **Likely cause of each bad line.** These are signs, not proof:

| Cause | When |
|---|---|
| TTS server | Late: the server's own time (`ttfa_ms`) is over the limit by itself, or grew at least twice as much as the rest of the wait. Gaps: the server's typical time was over the limit around then. Failed: the server was busy or had an error |
| Network or server gateway | Late: the same, but for the part outside `ttfa_ms`. That can include a queue the server doesn't time. Gaps: at least 5% of pings around then were slow or lost |
| This PC | Late or gaps: it paused for at least 0.1 seconds, long enough to explain the problem. This never overrides a slow server |
| API key limits | Failed: HTTP 429 or a limit error |
| Not clear | None of these fit. Gaps often end up here, because the server gives no times for later audio |

- **Moves to Deepgram:** how many calls the live app would have switched to Deepgram. That happens when first audio takes over 1.2 seconds, when a line stalls for over 1.2 seconds with nothing left to play, or when a line fails. These are the live app's provisional limits (`voice/tts_sessions.py`), copied into `backend/liveapp.go`, so update them there when they change. The simulated calls stay on this server, so the load doesn't drop. This doesn't decide whether a step passes.
- **Comparison:** with the latest earlier run that used the same settings, voices, server and lines. Reports made before the analysis was added don't say which server or lines they used, so the page asks you to check. Reports made before 4 December 2026 (late evening) counted the network as part of the wait, so they are never compared with newer runs.

**Match live app**

This makes Chatterbox calls load the server the way the live voice app does. It's off by default. Don't compare its results directly with runs that had it off. The one-call check never uses it.

| | Match live app off | On |
|---|---|---|
| Audio | 8 kHz µ-law | 16-bit at the rate you choose: 8 kHz (`slin`) by default. It must match the live `ENGINE_MEDIA_FORMAT` |
| Each line | `speak`, then `flush` | one `speak` with `"flush": true` |
| Ringing | none | each session opens while the phone rings, and unanswered calls hold one too. The next call rings before the current one ends |
| HTTP (`/v1/audio/speech`) | none | the greeting, some replies, and fillers (3 at once when a call is answered). If a greeting or reply isn't ready within 1 second of when it's due, or fails, the session says it |
| Interruptions | waits up to 5 seconds for `cleared` | no `cleared` within 1 second, or a dropped connection: the call goes on with a new connection. Nothing is sent if all the audio has already arrived |

- **The ringing, answered, filler and reply numbers are starting guesses.** Replace them with averages from your real calls. The live app saves some audio and uses it again in later calls. Set **Fillers per call** to 0 if all of its fillers are saved.
- **HTTP lines have their own results** and don't decide whether a step passes. They aren't in the line count, and they can't be interrupted. An answer must have `X-Encoding: pcm` (or `linear16`) and the right `X-Sample-Rate`, or it counts as failed, because the live app wouldn't play it.
- **Key limits:** the page estimates the peak sessions and the requests per minute. Both new sessions and HTTP lines count as requests.

**One-call check**

This gives the TTS admin what they need to find the cause of late lines. One Chatterbox call stays open and says a greeting and all 110 replies once each, with no interruptions. It takes about 17 minutes. It uses the voice in the request body. It needs at least 100 different lines, and fails if the call drops before the end. Use **your app's key**, not the load-test key.

Afterwards, download the late lines as a CSV. It includes:

| Column | Meaning |
|---|---|
| `textSentAt`, `flushSentAt`, `firstAudioAt`, `flushedAt` | UTC times: just before the text was sent, once the flush was sent, first audio received, `flushed` received |
| `waitMs`, `afterFlushMs` | time to first audio, from the text and from the flush |
| `withoutNetworkMs` | `waitMs` minus `pingMs`: what the line is judged on |
| `gapsBetween` | how many of the line's gaps came between sentences (after a `segment_done`) |
| `serverMs` | the server's own `ttfa_ms` (`/v1/sessions` only) |
| `outsideMs` | `waitMs` minus `serverMs`: time the server's figure doesn't include |
| `pingMs` | the latest network round trip on the same connection, measured while nobody is speaking |
| `chars`, `spokenChars`, `firstSentence` | characters sent (including tags), characters without tags, characters in the first sentence |
| `voice` | the voice this call asked for |
| `move` | why the live app would have moved the call to Deepgram, if it would have |
| `session` | the server's ID for the call, if it sends one |

If `outsideMs` is close to `pingMs`, the extra time is probably network delay. If `serverMs` is high, the delay is in the server. If `outsideMs` is much higher than `pingMs`, ask the admin what `ttfa_ms` leaves out, such as queueing. Keep this PC's clock synced so its times match the server's logs.

Step-by-step runs save these details for problem lines only, up to 500 per step. The details are also in the saved report, under `lineLog`.

**Before you run it**
- **Key limits:** the page shows how many open calls and new sessions per minute your key needs. It also has a parallel-sentence limit. If they are too low, you measure the key's limits instead of the GPU (look for HTTP 429).
- **Cache:** *Fresh audio for every line* adds a random `[[seed: N]]` to each Chatterbox line. Lines the server still marks as `cached` are counted and flagged (`/v1/sessions` only).
- **Timing:** avoid times when real calls use the same server. Run it from the machine or network your phone system uses, because network delay is included.
- **Wait limit:** it covers only the TTS. The caller also waits for speech recognition and the LLM.
- **Final check:** measure each step for 300 seconds or more. The page warns you when a result is based on fewer than 100 lines.

Only one load test or simulation (calls, STT, full call, LLM load test or LLM call) can run at a time. Reports are saved as `outputs/loadtests/<date>_<time>_calls.json`, without API keys. **Stop** hangs up every call straight away.

To run the simulator's own tests: `cd backend`, then `go test ./...`

## STT simulation

This answers "how many live calls can the speech-to-text hear at once, and is it still quick and accurate?" It tests our own STT (the OpenAI Realtime address the live app uses, such as `wss://<host>:9001/v1/audio/transcriptions/realtime`) and, if you tick it, Deepgram's Nova. Deepgram is billed, so it is off by default.

**The caller's voice.** Before the first run, a TTS voice (Chatterbox, or Deepgram if you pick it) speaks the `callerLines` in `test_cases.json` once: about 100 things callers say, such as yes and no, names, phone numbers, dates, email addresses, objections and long rambling answers. Each line is sent through a phone line (8 kHz, µ-law) and the silence around it is cut off. The lines are kept in `outputs/stt_clips/`, so later runs start at once and always hear exactly the same audio. Because the words are known, the test can check what the STT heard.

**Each simulated call**
- opens its own connection, as the live app does: for our own STT, `session.update` first, then the audio as `input_audio_buffer.append`; for Deepgram, `/v1/listen` with Nova at 8 kHz. Keys go in the `Authorization` header only, never in the address.
- sends audio in real time, 50 ms at a time, for the whole call: faint line noise while the agent talks (2-6 seconds), then a caller line. The sound reaches the STT at 16 kHz (our own STT, the live app's default) or 8 kHz (Deepgram).
- asks for the final words when the caller stops, at the moment the live app would: a `commit` after **300 ms** of quiet on our own STT, `Finalize` after **800 ms** on Deepgram. You can change both under *Live app timing*.
- lasts a random 60-180 seconds, and is replaced by a new call when it ends, so the number of open calls stays steady.

**Each caller turn is measured**
- **Reply:** from asking for the final words to getting them. This is the server's own speed. A reply over the limit (500 ms) is **slow**.
- **After stop:** from the caller stopping to the final words. This adds the live app's wait, so it is when the bot really has the words.
- **First words:** from the caller starting to the first partial words. If this grows under load, the server is falling behind the live audio.
- **Words right:** what was said against what was heard. Numbers count the same however they are written ("75021", "seven five zero two one"), and so do "OK" and "okay" or an email address said aloud. A wrong, missing or extra word counts as one word wrong.
- **No final:** no final words within 1.5 s of asking. The live app then uses the last partial words, so this is counted as a failure.

**A step passes when all of these are true:**
- At least 99% of turns get their final words within 500 ms of asking.
- No more than 1% of turns get no final words, and no more than 1% of calls fail to connect or are cut off.
- No more than 15% of words are wrong.

You can change all three numbers. The steps, ramp-up, measuring time, **Stop at the first failing step** and **Time left** work as in the call simulation.

**After the run**, the page sums up the result in plain words: how many calls it kept up with, how quick it was, whether it heard worse under load, what any errors mean (a busy server, a key limit, a wrong key) and what to do next. **Turns to check** lists every slow or missing turn and every turn with words wrong, worst first, with what was said and what was heard. Times are UTC, to match the server's logs. The CSV has all of them.

**Before you run it**
- **Key limits:** the STT key must allow at least as many sessions as your biggest step, or you measure the key instead of the server (look for HTTP 429).
- **Upload:** our own STT gets the audio as text, about 0.35 Mbit/s per call (35 Mbit/s for 100 calls). Deepgram gets about 0.13 Mbit/s per call. The page shows the total for your plan.
- **This PC:** if it can't send the audio on time, the summary says so, because slow results may then be this PC's fault.
- **Address:** the dev STT server only lets the office in. Put the address, key and model under **Providers → Own STT** (with **Test connection** to check them), or as `STT_URL`, `STT_API_KEY` and `STT_MODEL` in `.env`.

Reports are saved as `outputs/loadtests/<date>_<time>_stt.json`, without keys. They include the caller lines and every turn to check.

## Full call simulation

On a real call the voice and the speech-to-text work at the same time, often on the same GPU. Tested alone, each can look fine at a number of calls that they can't carry together. This page answers "how many calls can they hold together, and how long does the caller wait for the bot?"

**Each call** opens both, the way the live app does, and goes back and forth until it hangs up (after 60–180 s):

1. The bot says a line, exactly as the **Call simulation** page is set (connection, voices, "Match live app"). The caller's line stays open to the STT the whole time, with quiet line noise while the bot talks.
2. 0.3–0.8 s after the bot stops, the caller answers with one of the recorded caller lines from the STT simulation (`outputs/stt_clips`).
3. 300 ms after the caller stops (Own STT "asks after" on the STT page), the words are asked for. If they don't come within 1.5 s, the bot goes on with the partial words, as the live app does.
4. After the **thinking time** (0 by default; set it to your LLM's usual time to see the full wait), the bot asks the voice for its reply.

Nobody talks over the bot, and replies always go through the call's own connection, so every wait is measured.

**Each turn** gets the **caller wait**: from the caller's last sound to the bot's first sound. It's made of the live app's 300 ms, the STT reply, the thinking time and the voice starting. A turn is **good** when the caller waited no longer than the limit (1200 ms plus the thinking time), the bot's voice had no gaps and the STT sent its words in time.

**A step passes** when at least 95% of turns are good, no more than 1% had no final words or failed, no more than 15% of words were heard wrong, and no more than 1% of calls failed.

**After the run** a plain summary says how many calls they held together, what the caller's wait is made of and, where it fell behind, which side slowed down: the STT is checked against the STT page's reply limit (500 ms) and the voice against the Call simulation's first-audio limit (500 ms). Then compare with each one alone at the same number of calls: if each keeps up alone, they are slowing each other down.

The voice's address and key are on **Providers → Chatterbox**, the STT's on **Providers → Own STT**. Both keys must allow as many sessions as your biggest step.

Reports are saved as `outputs/loadtests/<date>_<time>_fullcall.json`, without keys, with every turn to check.

## LLMs

**Providers → LLMs** holds a list of LLMs. **Add LLM** for each one you want to test; every test page has a menu to pick which one to use. Each LLM has:

- **Address**: an OpenAI-compatible server, the way the live app connects to a custom model. Usually it ends in `/v1`, such as `https://<host>/v1`; the app asks `<address>/chat/completions`. The full `/chat/completions` address works too.
- **API key**: optional, sent as `Authorization: Bearer`. Leave it empty if your server has none.
- **Model**: the name the server knows the model by. **Test connection** lists the server's models (if it offers them), picks the first when the box is empty, and asks one short question.

Blank fields fall back to `LLM_URL`, `LLM_API_KEY` and `LLM_MODEL` in `.env`. Answers are streamed, so the first word can be timed. A thinking model's thinking is not counted as the first word.

## LLM load test

Steps of people asking at once (default 1, 5, 10, 25). Each person asks a random question from the 103 in `test_cases.json` (`llmPrompts`: small talk, phone-call questions, explanations, writing, sums and nonsense), waits for the whole answer, then asks the next one straight away. Every question is fresh: no chat history.

**Every answer is measured:** time to the first word, time to the whole answer, tokens in and out, tokens a second, whether it was cut off at the token limit, and errors.

**A step passes** when 95% of answers start within 800 ms and no more than 1% fail. Both can be changed, with the longest answer (300 tokens), the temperature and the system prompt.

**After the run:** a plain summary (how many people it keeps up with, the first word and whole answers there, tokens a second for each person and for everyone together, and why it fell behind), the step table, and the slowest and failed answers with the question and the answer. **All questions CSV** has every question of the run, for a spreadsheet. Reports are saved as `outputs/loadtests/<date>_<time>_llm.json` with every question and answer, without keys.

## LLM call simulation

The whole call flow, with an LLM on each side:

1. The **agent** LLM starts the call with its script (as if the person answered with "Hello?").
2. Its line is spoken by Chatterbox with the agent's voice and goes down a phone line to your own STT, in real time.
3. 300 ms after the line ends (Own STT "asks after" on the STT page), the words are asked for. What the STT heard, not what the LLM wrote, goes to the **caller** LLM, which answers the same way with its own voice.
4. They take turns until one says goodbye (the scripts are told to end with `[END]`) or the call reaches the line limit (12 by default).

Rules for speaking on a phone call (no stage directions, short turns, how to end) are added to both scripts. Each call keeps its STT connection open the whole time, with line noise between lines, as a real call does.

**Each line** gets its **wait**: from the other side stopping to this line starting. It's the 300 ms, the STT, the LLM writing the whole line and the voice making it. (The live app starts speaking after the LLM's first sentence and streams the voice, so a real caller waits a little less.) A line is **good** when the wait is within the limit (3000 ms) and the STT sent its words in time.

**A step passes** when 90% of lines are good, no more than 1% failed or had no final words, no more than 15% of words were heard wrong, and no more than 1% of calls failed.

**After the run:** a plain summary (how many calls they held, what the wait is made of, which part slowed down most), the step table, **Read a call** (each line as said and as heard, with its wait) and the lines to check. Reports are saved as `outputs/loadtests/<date>_<time>_llmcall.json` with up to 300 whole calls, without keys.

## Files

```
backend/          Go server: API, provider calls, audio checks, load-test engine
frontend/         React UI (src/), built into frontend/dist and served by the Go server
test_cases.json   tag palette, 61 test-suite lines, the call-simulation lines, the STT caller lines and the LLM questions (edit, then refresh the page)
outputs/          every generated clip (outputs/<date>/...), STT caller lines (stt_clips/) and load-test reports
.env.example      optional URLs / keys: DEEPGRAM_*, CHATTERBOX_URL / _API_KEY, STT_URL / _API_KEY / _MODEL, LLM_URL / _API_KEY / _MODEL
start.bat         build + run on Windows
```
