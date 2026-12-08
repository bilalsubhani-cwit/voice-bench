package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// STT simulation: holds N phone calls open to a speech-to-text server and raises N step by step.
//
// Every call streams audio in real time, 50 ms at a time, as the live app does: quiet while the agent
// talks, then a caller line (spoken once by a TTS voice and put through a phone line). When the caller
// stops, the call asks for the final words the way the live app does: a commit after CommitMs of quiet on
// our own STT, Finalize after FinalizeMs on Deepgram. Each caller turn is timed and its words checked.

const (
	sttChunk        = 50 * time.Millisecond   // the live app sends audio in pieces this long
	sttMissingAfter = 1500 * time.Millisecond // the live app's MISSING_FINAL_MS: it then uses the partial words
	sttFinishS      = 8.0                     // a step's last turns finishing: a line in progress plus the wait for its final
	maxProblemTurns = 3000
	callRetryWait   = time.Second
)

// Variables only so the tests can shorten them.
var (
	sttGiveUpAfter = 5 * time.Second // no final this long after asking: the turn is over without one
	agentFirstMinS = 1.5             // the agent's greeting before the caller's first line
	agentFirstMaxS = 3.0
	agentGapMinS   = 2.0 // the agent's reply between caller lines
	agentGapMaxS   = 6.0
)

type SttOptions struct {
	MinCallS   float64 `json:"minCallS"`
	MaxCallS   float64 `json:"maxCallS"`
	CommitMs   float64 `json:"commitMs"`   // own STT: quiet after the caller before the commit (live: 300)
	FinalizeMs float64 `json:"finalizeMs"` // Deepgram: quiet before Finalize (live: VAD 700 + nudge 100)
	MaxReplyMs float64 `json:"maxReplyMs"` // final words later than this after asking are "slow"
	GoodPct    float64 `json:"goodPct"`
	MaxWerPct  float64 `json:"maxWerPct"`
	RampS      float64 `json:"rampS"`
	HoldS      float64 `json:"holdS"`
	StopOnFail bool    `json:"stopOnFail"`
}

func (o SttOptions) validate() error {
	switch {
	case o.MinCallS < 10 || o.MaxCallS < o.MinCallS || o.MaxCallS > 3600:
		return errors.New("Call length must be 10-3600 seconds, shortest first")
	case o.CommitMs < 100 || o.CommitMs > 3000:
		return errors.New("Wait before asking for the words (own STT) must be 100-3000 ms")
	case o.FinalizeMs < 100 || o.FinalizeMs > 3000:
		return errors.New("Wait before asking for the words (Deepgram) must be 100-3000 ms")
	case o.MaxReplyMs < 20 || o.MaxReplyMs > 1500:
		return errors.New("Longest acceptable reply must be 20-1500 ms")
	case o.GoodPct < 50 || o.GoodPct > 100:
		return errors.New("Good turns needed must be 50-100%")
	case o.MaxWerPct < 1 || o.MaxWerPct > 100:
		return errors.New("Most word errors allowed must be 1-100%")
	case o.RampS < 0 || o.RampS > 600:
		return errors.New("Ramp-up must be 0-600 seconds")
	case o.HoldS < 30 || o.HoldS > 3600:
		return errors.New("Measuring time per step must be 30-3600 seconds")
	}
	return nil
}

// SttTarget is one speech-to-text server to test.
type SttTarget struct {
	Provider string `json:"provider"` // own or deepgram
	URL      string `json:"url"`      // own STT only
	APIKey   string `json:"apiKey"`
	Model    string `json:"model"`
	Rate     int    `json:"rate"` // own STT only; Deepgram gets the phone's 8 kHz, as in the live app
	Insecure bool   `json:"insecure"`
	Steps    []int  `json:"steps"`
}

var sttNames = map[string]string{"own": "Own STT", "deepgram": "Deepgram STT"}

// ------------------------------------------------------------------- one step

type sttStep struct {
	calls   int
	status  string // waiting, ramping, measuring, finishing, passed, failed, stopped, skipped
	reasons []string

	start, end, rampStart time.Time
	pending               int
	attempts, callsFailed int
	turns, good, slow     int
	missing, failed       int
	wordErrs, words       int
	replyMs, afterMs      []int64
	partialMs, connectMs  []int64
	openSum               float64
	openSamples           int
	openPeak              int64
	sentStart, sentEnd    int64
	pcWorst               time.Duration
	pcStalls              int
	errors                map[string]int
}

type SttStepSnapshot struct {
	Calls       int              `json:"calls"`
	Status      string           `json:"status"`
	Reasons     []string         `json:"reasons"`
	OpenAvg     float64          `json:"openAvg"`
	OpenPeak    int64            `json:"openPeak"`
	Attempts    int              `json:"attempts"`
	CallsFailed int              `json:"callsFailed"`
	Turns       int              `json:"turns"`
	Good        int              `json:"good"`
	Slow        int              `json:"slow"`
	Missing     int              `json:"missing"`
	Failed      int              `json:"failed"`
	Words       int              `json:"words"`
	WordErrPct  *float64         `json:"wordErrPct"`
	ReplyMs     map[string]int64 `json:"replyMs"`   // asking for the words -> final words
	AfterMs     map[string]int64 `json:"afterMs"`   // caller stopped -> final words
	PartialMs   map[string]int64 `json:"partialMs"` // caller started -> first words heard
	ConnectMs   map[string]int64 `json:"connectMs"`
	UploadMbps  *float64         `json:"uploadMbps"`
	MeasuredS   float64          `json:"measuredS"`
	PcWorstMs   int64            `json:"pcWorstMs"`
	PcStalls    int              `json:"pcStalls"`
	Errors      [][2]any         `json:"errors"`
}

// SttTurn is a caller turn worth a look: not good, or with words wrong. Times are UTC.
type SttTurn struct {
	At        string `json:"at"`
	Provider  string `json:"provider"`
	Calls     int    `json:"calls"`
	Call      int64  `json:"call"`
	Voice     string `json:"voice"`
	Result    string `json:"result"` // good, slow, missing, failed
	ReplyMs   *int64 `json:"replyMs"`
	AfterMs   *int64 `json:"afterMs"`
	PartialMs *int64 `json:"partialMs"`
	WordErrs  int    `json:"wordErrors"`
	Words     int    `json:"words"`
	Said      string `json:"said"`
	Heard     string `json:"heard"`
	Problem   string `json:"problem,omitempty"`
}

func toMs(d time.Duration) int64 { return (d.Microseconds() + 500) / 1000 }

func withP95(values []int64) map[string]int64 {
	out := percentiles(values)
	if len(values) > 0 {
		s := slices.Clone(values)
		slices.Sort(s)
		out["p95"] = s[int(math.Round(0.95*float64(len(s)-1)))]
	}
	return out
}

func (s *sttStep) addError(msg string) {
	if len(msg) > 200 {
		msg = msg[:200]
	}
	s.errors[msg]++
}

func (s *sttStep) verdict(o SttOptions) (bool, []string) {
	var why []string
	if s.attempts > 0 && 100*float64(s.callsFailed)/float64(s.attempts) > maxFailedPct {
		why = append(why, fmt.Sprintf("%d of %d calls could not connect or were cut off (more than %g%%)", s.callsFailed, s.attempts, maxFailedPct))
	}
	if s.turns == 0 {
		return false, append(why, "No caller turns were measured")
	}
	if lost := s.missing + s.failed; 100*float64(lost)/float64(s.turns) > maxFailedPct {
		why = append(why, fmt.Sprintf("%d of %d caller turns got no final words within %g s (more than %g%%)",
			lost, s.turns, sttMissingAfter.Seconds(), maxFailedPct))
	}
	if good := 100 * float64(s.good) / float64(s.turns); good < o.GoodPct {
		why = append(why, fmt.Sprintf("Only %.1f%% of turns got their final words within %g ms (needed %g%%)", good, o.MaxReplyMs, o.GoodPct))
	}
	if s.words > 0 {
		if wer := 100 * float64(s.wordErrs) / float64(s.words); wer > o.MaxWerPct {
			why = append(why, fmt.Sprintf("%.1f%% of words were heard wrong (limit %g%%)", wer, o.MaxWerPct))
		}
	}
	return len(why) == 0, why
}

func (s *sttStep) snapshot() SttStepSnapshot {
	out := SttStepSnapshot{Calls: s.calls, Status: s.status, Reasons: append([]string{}, s.reasons...), OpenPeak: s.openPeak,
		Attempts: s.attempts, CallsFailed: s.callsFailed, Turns: s.turns, Good: s.good, Slow: s.slow, Missing: s.missing,
		Failed: s.failed, Words: s.words, ReplyMs: withP95(s.replyMs), AfterMs: withP95(s.afterMs),
		PartialMs: withP95(s.partialMs), ConnectMs: withP95(s.connectMs), PcWorstMs: toMs(s.pcWorst), PcStalls: s.pcStalls,
		Errors: topErrors(s.errors, 8)}
	if s.words > 0 {
		out.WordErrPct = round1(100 * float64(s.wordErrs) / float64(s.words))
	}
	if s.openSamples > 0 {
		out.OpenAvg = *round1(s.openSum / float64(s.openSamples))
	}
	if !s.start.IsZero() {
		end := s.end
		if end.IsZero() {
			end = time.Now()
		}
		out.MeasuredS = *round1(end.Sub(s.start).Seconds())
		if out.MeasuredS > 1 && s.sentEnd > s.sentStart {
			out.UploadMbps = round1(float64(s.sentEnd-s.sentStart) * 8 / out.MeasuredS / 1e6)
		}
	}
	return out
}

// left is how long the step still needs. The caller holds the phase's lock.
func (s *sttStep) left(o SttOptions, now time.Time) float64 {
	since := func(t time.Time) float64 { return max(now.Sub(t).Seconds(), 0) }
	switch s.status {
	case "waiting":
		return o.RampS + o.HoldS + sttFinishS
	case "ramping":
		return max(o.RampS-since(s.rampStart), 0) + o.HoldS + sttFinishS
	case "measuring":
		return max(o.HoldS-since(s.start), 0) + sttFinishS
	case "finishing":
		return max(sttFinishS-since(s.end), 0)
	}
	return 0
}

// ------------------------------------------------------------------- one server

type sttPhase struct {
	t      SttTarget
	opts   SttOptions
	target string
	header map[string]string
	rate   int
	clips  []*sttClip
	audio  [][]byte // each clip at this server's rate
	noise  []byte   // a few seconds of open line, looped

	nextClip atomic.Int64
	nextID   atomic.Int64
	open     atomic.Int64
	sent     atomic.Int64 // bytes uploaded
	wg       sync.WaitGroup
	onError  func(msg string) // full call: where server errors go

	mu       sync.Mutex
	status   string // waiting, running, done, stopped, skipped
	steps    []*sttStep
	current  *sttStep // the step being measured
	watched  *sttStep // the same, until its last turn has finished
	problems []SttTurn
}

type SttPhaseSnapshot struct {
	Provider string            `json:"provider"`
	Name     string            `json:"name"`
	Model    string            `json:"model"`
	Rate     int               `json:"rate"`
	Host     string            `json:"host"`
	Status   string            `json:"status"`
	OpenNow  int64             `json:"openNow"`
	Passed   int               `json:"passed"`
	FailedAt int               `json:"failedAt"`
	Steps    []SttStepSnapshot `json:"steps"`
	Summary  []string          `json:"summary"`
}

func newSttPhase(t SttTarget, opts SttOptions) (*sttPhase, error) {
	name := sttNames[t.Provider]
	p := &sttPhase{t: t, opts: opts, status: "waiting", header: map[string]string{"User-Agent": "Voice Bench STT simulation"}}
	switch t.Provider {
	case "own":
		p.t.URL = firstNonEmpty(t.URL, env("STT_URL"))
		p.t.Model = firstNonEmpty(t.Model, env("STT_MODEL"), "nemotron-en")
		if p.t.URL == "" {
			return nil, errors.New("Own STT: enter its address, such as wss://<host>:9001/v1/audio/transcriptions/realtime")
		}
		target, err := ownSocketURL(p.t.URL, p.t.Model)
		if err != nil {
			return nil, fmt.Errorf("Own STT: %v", err)
		}
		p.target, p.rate = target, t.Rate
		if p.rate == 0 {
			p.rate = 16000
		}
		if !slices.Contains([]int{8000, 16000, 24000}, p.rate) {
			return nil, errors.New("Own STT: audio must be 8000, 16000 or 24000 Hz")
		}
		if key := firstNonEmpty(t.APIKey, env("STT_API_KEY")); key != "" {
			p.header["Authorization"] = "Bearer " + key // a header only, never the URL
		}
	case "deepgram":
		key := firstNonEmpty(t.APIKey, env("DEEPGRAM_API_KEY"))
		if key == "" {
			return nil, errors.New("Deepgram STT: the Deepgram API key is missing. Add it on the Providers page or set DEEPGRAM_API_KEY in .env")
		}
		p.t.Model = firstNonEmpty(t.Model, "nova-3")
		p.rate = phoneRate
		p.target = deepgramListen(p.t.Model, p.rate, int(opts.FinalizeMs))
		p.header["Authorization"] = "Token " + key
	default:
		return nil, fmt.Errorf("Unknown speech-to-text '%s'", t.Provider)
	}
	if len(t.Steps) == 0 || len(t.Steps) > 20 {
		return nil, fmt.Errorf("%s: enter 1-20 numbers of calls, e.g. 10, 25, 50", name)
	}
	steps := slices.Clone(t.Steps)
	slices.Sort(steps)
	for _, n := range slices.Compact(steps) {
		if n < 1 || n > 1000 {
			return nil, fmt.Errorf("%s: each number of calls must be 1-1000", name)
		}
		p.steps = append(p.steps, &sttStep{calls: n, status: "waiting", errors: map[string]int{}})
	}
	return p, nil
}

func (p *sttPhase) name() string { return sttNames[p.t.Provider] }

func (p *sttPhase) host() string {
	if u, err := url.Parse(p.target); err == nil {
		return u.Host
	}
	return ""
}

// setClips readies the caller lines at this server's rate.
func (p *sttPhase) setClips(clips []*sttClip) {
	p.clips = clips
	p.audio = make([][]byte, len(clips))
	for i, c := range clips {
		p.audio[i] = pcmBytes(resample(c.pcm8, phoneRate, p.rate))
	}
	p.noise = pcmBytes(lineNoise(3 * p.rate))
}

func (p *sttPhase) begin() *sttStep {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current != nil {
		p.current.pending++
	}
	return p.current
}

func (p *sttPhase) finish(step *sttStep, record func(*sttStep)) {
	if step == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	step.pending--
	if record != nil {
		record(step)
	}
}

// noteError counts an error in the step being measured, if any.
func (p *sttPhase) noteError(msg string) {
	if p.onError != nil { // a full call: the call's own step keeps the errors
		p.onError(msg)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.watched; s != nil {
		s.addError(msg)
	}
}

// ------------------------------------------------------------------- one call

// sttTurn is one caller line in a call.
type sttTurn struct {
	step       *sttStep
	clip       *sttClip
	started    time.Time // first piece of the line sent
	stopped    time.Time // last piece sent: the caller stopped
	asked      time.Time // commit or Finalize sent
	firstWords time.Time
	finalAt    time.Time
	heard      []string // final words; Deepgram can send them in pieces
	partial    string
	missed     bool // no final in time: partial is what the live app would have used
	done       bool
	told       bool // full call: handed to the bot
	problem    string
}

func (p *sttPhase) slot(ctx context.Context) {
	for ctx.Err() == nil {
		wait := p.call(ctx)
		sleepCtx(ctx, wait)
	}
}

// call runs one call and says how long to wait before the next one.
func (p *sttPhase) call(parent context.Context) time.Duration {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	id := p.nextID.Add(1)
	step := p.begin()
	began := time.Now()
	h := http.Header{}
	for k, v := range p.header {
		h.Set(k, v)
	}
	conn, err := dialSTT(ctx, p.target, h, p.t.Insecure, p.t.Provider == "deepgram")
	if err == nil {
		err = conn.start(ctx, p.t.Model, p.rate, "en")
		if err != nil {
			conn.close()
			err = &sttDialError{msg: "Could not start the session: " + plainNetError(err)}
		}
	}
	took := time.Since(began)
	if parent.Err() != nil {
		p.finish(step, nil)
		if conn != nil {
			conn.close()
		}
		return 0
	}
	p.finish(step, func(s *sttStep) {
		s.attempts++
		if err != nil {
			s.callsFailed++
			s.addError(err.Error())
		} else {
			s.connectMs = append(s.connectMs, toMs(took))
		}
	})
	if err != nil {
		var de *sttDialError
		if errors.As(err, &de) && de.retryAfter > 0 {
			return min(de.retryAfter, 30*time.Second)
		}
		return callRetryWait
	}
	conn.sent = func(n int) { p.sent.Add(int64(n)) }
	p.open.Add(1)
	defer p.open.Add(-1)
	defer conn.close()
	if dropped := p.talk(ctx, conn, id, began.Add(seconds(between(p.opts.MinCallS, p.opts.MaxCallS))), nil); dropped != "" {
		p.mu.Lock()
		if s := p.watched; s != nil {
			s.callsFailed++
			s.addError(dropped)
		}
		p.mu.Unlock()
		return callRetryWait
	}
	return 0
}

// talk streams the call until it ends. It returns why the call was cut off, or "".
//
// With a bot (a full call), the caller answers each time the bot finishes a line, and each turn is handed
// to the bot once its words are ready (or given up on) instead of being recorded here.
func (p *sttPhase) talk(ctx context.Context, conn *sttConn, id int64, hangUp time.Time, bot *botLink) string {
	askAfter := seconds(p.opts.CommitMs / 1000)
	if p.t.Provider == "deepgram" {
		askAfter = seconds(p.opts.FinalizeMs / 1000)
	}
	chunkBytes := 2 * p.rate * int(sttChunk/time.Millisecond) / 1000
	noisePos := rand.IntN(len(p.noise)/chunkBytes) * chunkBytes
	var turns []*sttTurn // not over yet, oldest first
	var speaking *sttTurn
	var audio []byte
	var pos int
	nextLine := time.Now().Add(seconds(between(agentFirstMinS, agentFirstMaxS)))
	var botDone <-chan time.Time // the bot finished a line
	if bot != nil {
		nextLine, botDone = never, bot.answer
	}
	var askAt time.Time
	var asking *sttTurn

	end := func(t *sttTurn, problem string) {
		t.done, t.problem = true, problem
		if bot != nil {
			bot.tell(t)
			return
		}
		p.record(id, t)
	}
	// dropAll ends the call's open turns: failed if the call was cut off, not counted if it was stopped.
	dropAll := func(why string) string {
		for _, t := range turns {
			if t.done {
				continue
			}
			if why == "" {
				t.done = true
				p.finish(t.step, nil)
			} else {
				end(t, why)
			}
		}
		return why
	}
	// oldest is the turn the server's words belong to: the oldest one still waiting for them.
	oldest := func(asked bool) *sttTurn {
		for _, t := range turns {
			if !t.done && (!asked || !t.asked.IsZero()) {
				return t
			}
		}
		return nil
	}

	// newest is the turn new partial words belong to: the latest one still listening for them.
	newest := func() *sttTurn {
		for i := len(turns) - 1; i >= 0; i-- {
			if t := turns[i]; !t.done && !t.missed {
				return t
			}
		}
		return nil
	}

	tick := time.NewTimer(0)
	defer tick.Stop()
	next := time.Now()
	for {
		select {
		case <-ctx.Done():
			dropAll("")
			return ""
		case at := <-botDone:
			nextLine = at.Add(seconds(between(callerPauseMinS, callerPauseMaxS)))
			continue
		case ev, ok := <-conn.events:
			if !ok {
				return dropAll("The connection was lost")
			}
			switch ev.kind {
			case "closed":
				if ctx.Err() != nil {
					dropAll("")
					return ""
				}
				return dropAll(ev.text)
			case "error":
				p.noteError(ev.text)
			case "partial":
				if t := newest(); t != nil {
					t.partial = ev.text
					if t.firstWords.IsZero() {
						t.firstWords = ev.at
					}
				}
			case "final":
				t := oldest(true)
				if t == nil { // the server ended a sentence on its own, before we asked
					if t = oldest(false); t != nil && ev.text != "" {
						t.heard = append(t.heard, ev.text)
					}
					continue
				}
				if ev.text != "" {
					t.heard = append(t.heard, ev.text)
				}
				if t.firstWords.IsZero() && ev.text != "" {
					t.firstWords = ev.at
				}
				if ev.done {
					t.finalAt = ev.at
					end(t, "")
				}
			case "empty":
				if t := oldest(true); t != nil && len(t.heard) > 0 { // what it had was already sent on its own
					t.finalAt = ev.at
					end(t, "")
				}
			}
			continue
		case <-tick.C:
		}

		now := time.Now()
		// Turns whose final words haven't come: the live app uses the partial words, then gives up on them.
		for _, t := range turns {
			if t.done || t.asked.IsZero() {
				continue
			}
			if waited := now.Sub(t.asked); waited >= sttGiveUpAfter {
				end(t, "")
			} else if waited >= sttMissingAfter && !t.missed {
				t.missed = true
				conn.forget.Store(true)
				if bot != nil {
					bot.tell(t) // the live app goes on with the partial words
				}
			}
		}
		turns = slices.DeleteFunc(turns, func(t *sttTurn) bool { return t.done })

		// The caller starts a line when the agent has finished, if the call has time for it.
		if speaking == nil && !now.Before(nextLine) && ctx.Err() == nil {
			i := int(p.nextClip.Add(1)-1) % len(p.clips)
			if now.Add(seconds(p.clips[i].durationS() + 1)).Before(hangUp) {
				speaking = &sttTurn{step: p.begin(), clip: p.clips[i]}
				audio, pos = p.audio[i], 0
				turns = append(turns, speaking)
			}
		}

		// This piece of audio: the caller's line, or the open line.
		piece := make([]byte, chunkBytes)
		filled := 0
		if speaking != nil {
			filled = copy(piece, audio[pos:])
			pos += filled
		}
		for filled < chunkBytes {
			n := copy(piece[filled:], p.noise[noisePos:])
			filled += n
			noisePos = (noisePos + n) % len(p.noise)
		}
		if err := conn.send(ctx, piece); err != nil {
			if ctx.Err() != nil {
				dropAll("")
				return ""
			}
			return dropAll("Sending audio failed: " + plainNetError(err))
		}
		sentAt := time.Now()
		if speaking != nil {
			if speaking.started.IsZero() {
				speaking.started = sentAt
			}
			if pos >= len(audio) { // the caller stopped
				speaking.stopped = sentAt
				asking, askAt = speaking, sentAt.Add(askAfter)
				nextLine = sentAt.Add(seconds(between(agentGapMinS, agentGapMaxS)))
				if bot != nil {
					nextLine = never // the caller waits for the bot's reply
				}
				speaking = nil
			}
		}
		if asking != nil && !sentAt.Before(askAt.Add(-sttChunk/2)) {
			if err := conn.endTurn(ctx); err != nil {
				if ctx.Err() != nil {
					dropAll("")
					return ""
				}
				return dropAll("Asking for the words failed: " + plainNetError(err))
			}
			asking.asked = time.Now()
			asking = nil
		}

		// The call ends once it is over and its last line has its words, or has given up on them.
		if now.After(hangUp) && speaking == nil && asking == nil && len(turns) == 0 {
			return ""
		}
		next = next.Add(sttChunk)
		if behind := time.Since(next); behind > time.Second {
			next = time.Now() // this PC fell far behind; don't send a burst of old audio
		}
		tick.Reset(time.Until(next))
	}
}

// record counts a finished turn in the step it began in.
func (p *sttPhase) record(call int64, t *sttTurn) {
	heard := joinWords(t.heard)
	result := "good"
	var reply, after, first *int64
	if !t.firstWords.IsZero() && !t.started.IsZero() {
		v := toMs(t.firstWords.Sub(t.started))
		first = &v
	}
	switch {
	case t.problem != "":
		result = "failed"
	case t.finalAt.IsZero():
		result, heard = "missing", t.partial // the live app uses the last partial words
	default:
		r, a := toMs(max(t.finalAt.Sub(t.asked), 0)), toMs(t.finalAt.Sub(t.stopped))
		reply, after = &r, &a
		if t.finalAt.Sub(t.asked) > sttMissingAfter {
			result, heard = "missing", t.partial
		} else if float64(r) > p.opts.MaxReplyMs {
			result = "slow"
		}
	}
	errs, words := wordErrors(t.clip.text, heard)
	p.finish(t.step, func(s *sttStep) {
		s.turns++
		switch result {
		case "good":
			s.good++
		case "slow":
			s.slow++
		case "missing":
			s.missing++
		case "failed":
			s.failed++
		}
		if result != "failed" {
			s.wordErrs += errs
			s.words += words
		}
		if reply != nil {
			s.replyMs = append(s.replyMs, *reply)
			s.afterMs = append(s.afterMs, *after)
		}
		if first != nil {
			s.partialMs = append(s.partialMs, *first)
		}
		if (result != "good" || errs > 0) && len(p.problems) < maxProblemTurns {
			at := t.started
			if at.IsZero() {
				at = time.Now()
			}
			p.problems = append(p.problems, SttTurn{At: at.UTC().Format("2006-01-02T15:04:05.000Z"), Provider: p.t.Provider,
				Calls: s.calls, Call: call, Voice: t.clip.voice, Result: result, ReplyMs: reply, AfterMs: after, PartialMs: first,
				WordErrs: errs, Words: words, Said: t.clip.text, Heard: heard, Problem: t.problem})
		}
	})
}

func joinWords(parts []string) string {
	out := ""
	for _, s := range parts {
		if s != "" {
			if out != "" {
				out += " "
			}
			out += s
		}
	}
	return out
}

// watchPC notes when this PC was too busy to send audio on time: then the server isn't to blame.
func (p *sttPhase) watchPC(ctx context.Context) {
	for {
		due := time.Now().Add(pcCheckEvery)
		if !sleepCtx(ctx, pcCheckEvery) {
			return
		}
		late := time.Since(due)
		p.mu.Lock()
		if s := p.watched; s != nil {
			s.pcWorst = max(s.pcWorst, late)
			if late >= pcPauseMin {
				s.pcStalls++
			}
		}
		p.mu.Unlock()
	}
}

// ------------------------------------------------------------------- steps

func (p *sttPhase) run(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	p.mu.Lock()
	p.status = "running"
	p.mu.Unlock()
	p.wg.Add(1)
	go func() { defer p.wg.Done(); p.watchPC(ctx) }()

	slots, failed := 0, false
	for _, step := range p.steps {
		if failed && p.opts.StopOnFail {
			p.mu.Lock()
			step.status = "skipped"
			p.mu.Unlock()
			continue
		}
		log.Printf("STT simulation: %s: %d calls", p.name(), step.calls)
		p.mu.Lock()
		step.status, step.rampStart = "ramping", time.Now()
		p.mu.Unlock()
		gap := seconds(p.opts.RampS / float64(max(step.calls-slots, 1)))
		for ; slots < step.calls && ctx.Err() == nil; slots++ {
			p.wg.Add(1)
			go func() { defer p.wg.Done(); p.slot(ctx) }()
			sleepCtx(ctx, gap)
		}

		p.mu.Lock()
		step.status, step.start, step.sentStart, p.current, p.watched = "measuring", time.Now(), p.sent.Load(), step, step
		p.mu.Unlock()
		for end := step.start.Add(seconds(p.opts.HoldS)); time.Now().Before(end); {
			if !sleepCtx(ctx, min(250*time.Millisecond, time.Until(end))) {
				break
			}
			open := p.open.Load()
			p.mu.Lock()
			step.openSum += float64(open)
			step.openSamples++
			step.openPeak = max(step.openPeak, open)
			p.mu.Unlock()
		}

		p.mu.Lock()
		step.status, step.end, step.sentEnd, p.current = "finishing", time.Now(), p.sent.Load(), nil
		p.mu.Unlock()
		for ctx.Err() == nil {
			p.mu.Lock()
			pending := step.pending
			p.mu.Unlock()
			if pending <= 0 {
				break
			}
			sleepCtx(ctx, 50*time.Millisecond)
		}

		p.mu.Lock()
		p.watched = nil
		if ctx.Err() != nil {
			step.status = "stopped"
		} else if ok, why := step.verdict(p.opts); ok {
			step.status = "passed"
		} else {
			step.status, step.reasons, failed = "failed", why, true
		}
		status := step.status
		p.mu.Unlock()
		log.Printf("STT simulation: %s: %d calls %s", p.name(), step.calls, status)
		if ctx.Err() != nil {
			break
		}
	}
	cancel()
	p.wg.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status = "done"
	if parent.Err() != nil {
		p.status = "stopped"
		for _, s := range p.steps {
			if s.status == "waiting" {
				s.status = "skipped"
			}
		}
	}
}

func (p *sttPhase) snapshot() SttPhaseSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := SttPhaseSnapshot{Provider: p.t.Provider, Name: p.name(), Model: p.t.Model, Rate: p.rate, Host: p.host(),
		Status: p.status, OpenNow: p.open.Load(), Summary: []string{}}
	for _, s := range p.steps {
		out.Steps = append(out.Steps, s.snapshot())
		if s.status == "passed" && out.FailedAt == 0 {
			out.Passed = s.calls
		}
		if s.status == "failed" && out.FailedAt == 0 {
			out.FailedAt = s.calls
		}
	}
	return out
}

// ------------------------------------------------------------------- whole run

// SttPrep is the caller lines being made before the calls start.
type SttPrep struct {
	Done  int    `json:"done"`
	Total int    `json:"total"`
	Error string `json:"error,omitempty"`
}

type SttSim struct {
	phases  []*sttPhase
	opts    SttOptions
	voice   CallerVoice
	lines   []string
	ctx     context.Context
	cancel  context.CancelFunc
	outputs string

	startedAt  time.Time
	mu         sync.Mutex
	running    bool
	prep       SttPrep
	preparing  bool
	finishedAt time.Time
	report     string
	summaries  map[string][]string
}

type SttSnapshot struct {
	Running    bool               `json:"running"`
	Stopping   bool               `json:"stopping"`
	StartedAt  string             `json:"startedAt,omitempty"`
	FinishedAt *string            `json:"finishedAt"`
	Report     *string            `json:"report"`
	Prep       *SttPrep           `json:"prep,omitempty"`
	TimeLeft   *TimeLeft          `json:"timeLeft,omitempty"`
	Options    *SttOptions        `json:"options"`
	Voice      string             `json:"voice"`
	Lines      int                `json:"lines"`
	Phases     []SttPhaseSnapshot `json:"phases"`
}

func newSttSim(phases []*sttPhase, opts SttOptions, voice CallerVoice, lines []string, outputs string) *SttSim {
	ctx, cancel := context.WithCancel(context.Background())
	return &SttSim{phases: phases, opts: opts, voice: voice, lines: lines, ctx: ctx, cancel: cancel, outputs: outputs,
		startedAt: time.Now(), running: true, preparing: true, prep: SttPrep{Total: len(lines)}, summaries: map[string][]string{}}
}

func (s *SttSim) Running() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.running }

func (s *SttSim) Run() {
	defer s.cancel()
	clips, err := makeClips(s.ctx, filepath.Join(s.outputs, "stt_clips"), s.voice, s.lines, func(done int) {
		s.mu.Lock()
		s.prep.Done = max(s.prep.Done, done)
		s.mu.Unlock()
	})
	s.mu.Lock()
	s.preparing = false
	if err != nil && s.ctx.Err() == nil {
		s.prep.Error = "Could not make the caller lines: " + err.Error()
		log.Printf("STT simulation: %s", s.prep.Error)
	}
	s.mu.Unlock()
	for _, p := range s.phases {
		if err != nil || s.ctx.Err() != nil {
			p.mu.Lock()
			p.status = "skipped"
			for _, st := range p.steps {
				st.status = "skipped"
			}
			p.mu.Unlock()
			continue
		}
		p.setClips(clips)
		p.run(s.ctx)
	}
	s.mu.Lock()
	s.finishedAt = time.Now()
	s.mu.Unlock()
	for _, p := range s.phases {
		summary := sttSummary(p.snapshot(), s.opts)
		s.mu.Lock()
		s.summaries[p.t.Provider] = summary
		s.mu.Unlock()
	}
	report := s.saveReport()
	s.mu.Lock()
	s.report, s.running = report, false
	s.mu.Unlock()
}

func (s *SttSim) timeLeft(now time.Time) *TimeLeft {
	s.mu.Lock()
	going := s.running && !s.preparing && s.finishedAt.IsZero() && s.ctx.Err() == nil && s.prep.Error == ""
	s.mu.Unlock()
	if !going {
		return nil
	}
	var out TimeLeft
	for _, p := range s.phases {
		p.mu.Lock()
		failed := false
		for i, st := range p.steps {
			waiting := st.status == "waiting"
			if waiting && failed && p.opts.StopOnFail {
				continue
			}
			failed = failed || st.status == "failed"
			left := st.left(p.opts, now)
			out.TotalS += left
			if !waiting {
				out.StepS += left
			} else if i > 0 && p.opts.StopOnFail {
				out.UpTo = true
			}
		}
		p.mu.Unlock()
	}
	out.TotalS, out.StepS = *round1(out.TotalS), *round1(out.StepS)
	return &out
}

func (s *SttSim) Snapshot() SttSnapshot {
	const layout = "2006-01-02T15:04:05"
	s.mu.Lock()
	out := SttSnapshot{Running: s.running, StartedAt: s.startedAt.Format(layout), Options: &s.opts, Lines: len(s.lines),
		Voice: providerNames[s.voice.Provider]}
	if s.preparing || s.prep.Error != "" {
		prep := s.prep
		out.Prep = &prep
	}
	if !s.finishedAt.IsZero() {
		f := s.finishedAt.Format(layout)
		out.FinishedAt = &f
	}
	if s.report != "" {
		r := s.report
		out.Report = &r
	}
	summaries := s.summaries
	s.mu.Unlock()
	out.Stopping = out.Running && s.ctx.Err() != nil
	out.TimeLeft = s.timeLeft(time.Now())
	for _, p := range s.phases {
		ph := p.snapshot()
		if sum := summaries[ph.Provider]; sum != nil {
			ph.Summary = sum
		}
		out.Phases = append(out.Phases, ph)
	}
	return out
}

// turns are the caller turns worth a look, from every server, oldest first.
func (s *SttSim) turns() []SttTurn {
	out := []SttTurn{}
	for _, p := range s.phases {
		p.mu.Lock()
		out = append(out, p.problems...)
		p.mu.Unlock()
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].At < out[b].At })
	return out
}

// saveReport writes the results. Keys only ever travel in headers, so none can end up in it.
func (s *SttSim) saveReport() string {
	snap := s.Snapshot()
	snap.Running = false
	data, _ := json.MarshalIndent(struct {
		SttSnapshot
		CallerLines []string  `json:"callerLines"`
		Turns       []SttTurn `json:"turnsToCheck"`
	}{snap, s.lines, s.turns()}, "", "  ")
	dir := filepath.Join(s.outputs, "loadtests")
	name := s.startedAt.Format("2006-01-02_150405") + "_stt.json"
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, name), data, 0o644)
	}
	if err != nil {
		log.Printf("could not save STT simulation report: %v", err)
		return ""
	}
	return "loadtests/" + name
}

// ------------------------------------------------------------------- HTTP

type sttRequest struct {
	Options SttOptions  `json:"options"`
	Voice   CallerVoice `json:"voice"`
	Lines   []string    `json:"lines"`
	Targets []SttTarget `json:"targets"`
}

func (r *sttRequest) build() ([]*sttPhase, []string, error) {
	if err := r.Options.validate(); err != nil {
		return nil, nil, err
	}
	lines := nonBlank(r.Lines)
	if len(lines) < 10 {
		return nil, nil, errors.New("The STT simulation needs at least 10 caller lines (callerLines in test_cases.json)")
	}
	if len(lines) > 500 {
		return nil, nil, errors.New("Use at most 500 caller lines")
	}
	if _, ok := providerNames[r.Voice.Provider]; !ok {
		return nil, nil, errors.New("Pick who speaks the caller lines: Deepgram or Chatterbox")
	}
	var phases []*sttPhase
	for _, t := range r.Targets {
		p, err := newSttPhase(t, r.Options)
		if err != nil {
			return nil, nil, err
		}
		phases = append(phases, p)
	}
	if len(phases) == 0 {
		return nil, nil, errors.New("Tick at least one speech-to-text to test")
	}
	return phases, lines, nil
}

func (a *App) currentStt() *SttSim { a.loadMu.Lock(); defer a.loadMu.Unlock(); return a.stt }

func (a *App) handleSttStatus(w http.ResponseWriter, r *http.Request) {
	if s := a.currentStt(); s != nil {
		writeJSON(w, 200, s.Snapshot())
		return
	}
	writeJSON(w, 200, SttSnapshot{Phases: []SttPhaseSnapshot{}})
}

func (a *App) handleSttStop(w http.ResponseWriter, r *http.Request) {
	if s := a.currentStt(); s != nil {
		s.cancel()
	}
	a.handleSttStatus(w, r)
}

func (a *App) handleSttTurns(w http.ResponseWriter, r *http.Request) {
	turns := []SttTurn{}
	if s := a.currentStt(); s != nil {
		turns = s.turns()
	}
	writeJSON(w, 200, map[string]any{"turns": turns})
}

func (a *App) handleSttStart(w http.ResponseWriter, r *http.Request) {
	var req sttRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "Request body must be JSON"})
		return
	}
	phases, lines, err := req.build()
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	a.loadMu.Lock()
	defer a.loadMu.Unlock()
	if msg := a.busyLocked(); msg != "" {
		writeJSON(w, 409, map[string]any{"error": msg})
		return
	}
	s := newSttSim(phases, req.Options, req.Voice, lines, a.outputs)
	a.stt = s
	go s.Run()
	writeJSON(w, 200, s.Snapshot())
}
