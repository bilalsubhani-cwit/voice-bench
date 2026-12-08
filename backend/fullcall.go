package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Full call simulation: the voice (TTS) and the speech-to-text (STT) on the same calls, as on a real call.
//
// Each call runs the Call simulation's bot (SimPhase.converse) and the STT simulation's caller line
// (sttPhase.talk) side by side. The bot says a line; the caller answers with a recorded line; when the
// STT has the words (or the live app would give up waiting for them), the bot replies after an optional
// thinking time. The STT hears the line all call long, quiet line noise while the bot talks.
//
// Per turn the headline is the caller's wait: from the caller's last sound to the bot's first sound.

const (
	callerPauseMinS = 0.3 // the caller starts answering this long after the bot stops
	callerPauseMaxS = 0.8
)

// fullTurnRoom: a turn needs about this long; with less of the call left, the call ends. A variable only
// so the tests can shorten it.
var fullTurnRoom = 8 * time.Second

// never is a time that doesn't come: a caller line that waits for the bot.
var never = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// ------------------------------------------------------------------- the link between bot and caller

// botLink ties one call's caller line (STT) to its bot (TTS).
type botLink struct {
	answer chan time.Time  // the bot finished a line at this time: the caller answers
	ready  chan callerTurn // the caller's turn is over enough for the bot to reply
}

func newBotLink() *botLink {
	return &botLink{answer: make(chan time.Time, 1), ready: make(chan callerTurn, 4)}
}

// callerTurn is what the bot learns about a caller's turn: a copy, so the two sides share nothing.
type callerTurn struct {
	said, voice, heard, problem      string
	started, stopped, asked, finalAt time.Time
	missed                           bool // no final words in time: heard is the partial words
}

// tell hands a turn to the bot, once.
func (b *botLink) tell(t *sttTurn) {
	if t.told {
		return
	}
	t.told = true
	ct := callerTurn{said: t.clip.text, voice: t.clip.voice, heard: joinWords(t.heard), problem: t.problem,
		started: t.started, stopped: t.stopped, asked: t.asked, finalAt: t.finalAt}
	if t.finalAt.IsZero() || t.finalAt.Sub(t.asked) > sttMissingAfter {
		ct.missed, ct.heard, ct.finalAt = true, t.partial, time.Time{} // the live app goes on with the partial words
	}
	select {
	case b.ready <- ct:
	default:
	}
}

// ------------------------------------------------------------------- options and results

type FullOptions struct {
	ThinkingMs    float64 `json:"thinkingMs"`    // stands in for the LLM between the caller's words and the bot's reply
	MaxWaitMs     float64 `json:"maxWaitMs"`     // longest acceptable caller wait, without the thinking time
	GoodPct       float64 `json:"goodPct"`       // turns that must be good
	MaxWerPct     float64 `json:"maxWerPct"`     // most words wrong
	CommitMs      float64 `json:"commitMs"`      // quiet after the caller before asking for the words (live: 300)
	SttMaxReplyMs float64 `json:"sttMaxReplyMs"` // the STT page's limit: used to say which side slowed down
}

func (o FullOptions) validate() error {
	switch {
	case o.ThinkingMs < 0 || o.ThinkingMs > 10000:
		return errors.New("Thinking time must be 0-10000 ms")
	case o.MaxWaitMs < 100 || o.MaxWaitMs > 20000:
		return errors.New("Longest acceptable caller wait must be 100-20000 ms")
	case o.GoodPct < 50 || o.GoodPct > 100:
		return errors.New("Good turns needed must be 50-100%")
	case o.MaxWerPct < 1 || o.MaxWerPct > 100:
		return errors.New("Most words wrong must be 1-100%")
	case o.CommitMs < 50 || o.CommitMs > 3000:
		return errors.New("Own STT asks after must be 50-3000 ms")
	case o.SttMaxReplyMs < 50 || o.SttMaxReplyMs > 10000:
		return errors.New("The STT reply limit must be 50-10000 ms")
	}
	return nil
}

// limitMs is the caller-wait limit with the thinking time, so a thinking time alone fails nothing.
func (o FullOptions) limitMs() float64 { return o.MaxWaitMs + o.ThinkingMs }

// fullSide is what a SimPhase needs to run full calls.
type fullSide struct {
	stt  *sttPhase
	opts FullOptions

	mu       sync.Mutex
	problems []FullTurn
}

type fullStats struct {
	turns, good, slow, gappy, noFinal, failed int
	waitMs, sttReplyMs, ttsFirstMs            []int64
	wordErrs, words                           int
	sentStart, sentEnd                        int64
}

type FullStepSnapshot struct {
	Turns      int              `json:"turns"`
	Good       int              `json:"good"`
	Slow       int              `json:"slow"`
	Gappy      int              `json:"gappy"`
	NoFinal    int              `json:"noFinal"`
	Failed     int              `json:"failed"`
	WaitMs     map[string]int64 `json:"waitMs"`
	SttReplyMs map[string]int64 `json:"sttReplyMs"`
	TtsFirstMs map[string]int64 `json:"ttsFirstMs"`
	WordErrPct *float64         `json:"wordErrPct"`
	UploadMbps *float64         `json:"uploadMbps"`
}

func (f *fullStats) snapshot(measuredS float64) *FullStepSnapshot {
	out := &FullStepSnapshot{Turns: f.turns, Good: f.good, Slow: f.slow, Gappy: f.gappy, NoFinal: f.noFinal, Failed: f.failed,
		WaitMs: withP95(f.waitMs), SttReplyMs: withP95(f.sttReplyMs), TtsFirstMs: withP95(f.ttsFirstMs)}
	if f.words > 0 {
		out.WordErrPct = round1(100 * float64(f.wordErrs) / float64(f.words))
	}
	if measuredS > 1 && f.sentEnd > f.sentStart {
		out.UploadMbps = round1(float64(f.sentEnd-f.sentStart) * 8 / measuredS / 1e6)
	}
	return out
}

// FullTurn is a turn to check: not good, or with words wrong.
type FullTurn struct {
	At         string `json:"at"`
	Calls      int    `json:"calls"`
	Call       int64  `json:"call"`
	Voice      string `json:"voice"` // the caller's
	Result     string `json:"result"`
	Problem    string `json:"problem,omitempty"`
	WaitMs     *int64 `json:"waitMs"`
	SttReplyMs *int64 `json:"sttReplyMs"`
	TtsFirstMs *int64 `json:"ttsFirstMs"`
	WordErrs   int    `json:"wordErrors"`
	Words      int    `json:"words"`
	Said       string `json:"said"`
	Heard      string `json:"heard"`
}

// verdict decides a step of full calls, and says why it failed.
func (f *fullSide) verdict(s *simStep) (bool, []string) {
	o, st := f.opts, s.full
	var why []string
	pct := func(n, of int) float64 { return 100 * float64(n) / float64(max(of, 1)) }
	if st.turns == 0 {
		why = append(why, "No caller turn was measured, so there is nothing to judge")
	} else {
		if g := pct(st.good, st.turns); g < o.GoodPct {
			why = append(why, fmt.Sprintf("Only %.1f%% of turns were good (needs %g%%): %d slow (the caller waited over %g ms), %d with gaps in the bot's voice, %d with no final words, %d failed",
				g, o.GoodPct, st.slow, o.limitMs(), st.gappy, st.noFinal, st.failed))
		}
		if bad := pct(st.noFinal+st.failed, st.turns); bad > maxFailedPct {
			why = append(why, fmt.Sprintf("%.1f%% of turns had no final words or failed (limit %g%%)", bad, maxFailedPct))
		}
		if wer := pct(st.wordErrs, st.words); st.words > 0 && wer > o.MaxWerPct {
			why = append(why, fmt.Sprintf("%.1f%% of the caller's words were heard wrong (limit %g%%)", wer, o.MaxWerPct))
		}
	}
	if fc := pct(s.callsFailed, max(s.attempts, len(s.heard))); fc > maxFailedPct {
		why = append(why, fmt.Sprintf("%d calls could not connect or were dropped (%.1f%%, limit %g%%)", s.callsFailed, fc, maxFailedPct))
	}
	if s.openSamples > 0 {
		if avg := s.openSum / float64(s.openSamples); avg < 0.95*float64(s.calls) {
			why = append(why, fmt.Sprintf("Only %.0f of %d calls were open on average, so the target was never reached", avg, s.calls))
		}
	}
	return len(why) == 0, why
}

// ------------------------------------------------------------------- one call

// fullCaller is one call's caller, as the bot sees it.
type fullCaller struct {
	p       *SimPhase
	id      int64
	bot     *botLink
	done    <-chan struct{} // the caller's line has ended
	why     *string         // why, once done is closed ("" if the call was stopped)
	pending *pendingTurn    // a caller turn waiting for the bot's reply
}

type pendingTurn struct {
	step  *simStep
	turn  callerTurn
	asked time.Time // the bot asked for its reply
}

// fullTalk is an answered full call: it opens the caller's line to the STT, then holds the conversation.
func (p *SimPhase) fullTalk(ctx context.Context, conn *simConn, next func(int) (string, bool), deadline time.Time) time.Duration {
	f := p.full
	h := http.Header{}
	for k, v := range f.stt.header {
		h.Set(k, v)
	}
	sconn, err := dialSTT(ctx, f.stt.target, h, f.stt.t.Insecure, false)
	if err == nil {
		if err = sconn.start(ctx, f.stt.t.Model, f.stt.rate, "en"); err != nil {
			sconn.close()
			err = &sttDialError{msg: "Could not start the session: " + plainNetError(err)}
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			conn.drop()
			return 0
		}
		msg := "Speech-to-text: " + err.Error()
		p.finish(p.begin(), func(s *simStep) {
			s.callsFailed++
			s.voice(conn.voice).callsFailed++
			s.callCauses[failureCause(msg)]++
			s.addError(msg)
		})
		conn.hangUp()
		wait := 2 * time.Second // never hammer a server that is turning calls away
		var de *sttDialError
		if errors.As(err, &de) {
			wait = min(max(wait, de.retryAfter), 30*time.Second)
		}
		return wait
	}
	sconn.sent = func(n int) { f.stt.sent.Add(int64(n)) }

	sctx, stop := context.WithCancel(ctx)
	done, why := make(chan struct{}), new(string)
	bot := newBotLink()
	go func() {
		defer close(done)
		*why = f.stt.talk(sctx, sconn, 0, never, bot)
	}()
	caller := &fullCaller{p: p, bot: bot, done: done, why: why}
	wait := p.converse(ctx, conn, next, deadline, 0, caller)
	caller.abandon()
	stop()
	<-done
	sconn.close()
	return wait
}

// answer is the caller's turn: it starts when the bot has finished its line and ends when the bot may
// reply. It returns what conn.listen does: "" to go on, "hangup", "stop", or why the call broke.
func (c *fullCaller) answer(ctx context.Context, conn *simConn, deadline time.Time) string {
	if time.Until(deadline) < fullTurnRoom {
		return "hangup"
	}
	step := c.p.begin()
	select {
	case c.bot.answer <- time.Now():
	default:
	}
	for {
		select {
		case <-ctx.Done():
			c.p.finish(step, nil)
			return "stop"
		case <-c.done:
			if ctx.Err() != nil {
				c.p.finish(step, nil)
				return "stop"
			}
			msg := "Speech-to-text: " + firstNonEmpty(*c.why, "the connection ended")
			c.record(step, callerTurn{problem: msg}, nil, time.Time{})
			return msg
		case m := <-conn.msgs:
			if m.err != nil {
				c.p.finish(step, nil) // the call counts as failed; the turn never got its reply
				if ctx.Err() != nil {
					return "stop"
				}
				return "Call dropped: " + closeReason(m.err)
			}
			if eventType(m.event) == "flushed" {
				conn.interrupted = false
			}
		case t := <-c.bot.ready:
			if t.problem != "" {
				msg := "Speech-to-text: " + t.problem
				t.problem = msg
				c.record(step, t, nil, time.Time{})
				return msg
			}
			if !sleepCtx(ctx, seconds(c.p.full.opts.ThinkingMs/1000)) {
				c.p.finish(step, nil)
				return "stop"
			}
			c.pending = &pendingTurn{step: step, turn: t, asked: time.Now()}
			return ""
		}
	}
}

// replied completes the waiting turn with the bot's reply.
func (c *fullCaller) replied(r lineResult) {
	if pt := c.pending; pt != nil {
		c.pending = nil
		c.record(pt.step, pt.turn, &r, pt.asked)
	}
}

// abandon lets go of a turn the bot never replied to (the call ended), so its step can finish.
func (c *fullCaller) abandon() {
	if pt := c.pending; pt != nil {
		c.pending = nil
		c.p.finish(pt.step, nil)
	}
}

// record counts a turn in the step it began in. r is the bot's reply (nil if there was none).
func (c *fullCaller) record(step *simStep, t callerTurn, r *lineResult, asked time.Time) {
	f := c.p.full
	result, problem := "good", t.problem
	var wait, reply, first *int64
	if r != nil && r.started {
		w, fa := toMs(asked.Sub(t.stopped)+r.first), toMs(r.first)
		wait, first = &w, &fa
	}
	if !t.finalAt.IsZero() && !t.asked.IsZero() {
		v := toMs(max(t.finalAt.Sub(t.asked), 0))
		reply = &v
	}
	switch {
	case problem != "":
		result = "failed"
	case r != nil && r.problem() != "":
		result, problem = "failed", "Bot's voice: "+r.problem()
	case r == nil || !r.started:
		result, problem = "failed", "The bot's reply never started"
	case t.missed:
		result = "no final"
	case float64(*wait) > f.opts.limitMs():
		result = "slow"
	case r.gaps > 0:
		result = "gaps"
	}
	errs, words := 0, 0
	if result != "failed" {
		errs, words = wordErrors(t.said, t.heard)
	}
	c.p.finish(step, func(s *simStep) {
		st := s.full
		st.turns++
		switch result {
		case "good":
			st.good++
		case "slow":
			st.slow++
		case "gaps":
			st.gappy++
		case "no final":
			st.noFinal++
		case "failed":
			st.failed++
		}
		st.wordErrs += errs
		st.words += words
		if wait != nil {
			st.waitMs = append(st.waitMs, *wait)
			st.ttsFirstMs = append(st.ttsFirstMs, *first)
		}
		if reply != nil {
			st.sttReplyMs = append(st.sttReplyMs, *reply)
		}
		if result == "good" && errs == 0 {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.problems) < maxProblemTurns {
			at := t.started
			if at.IsZero() {
				at = time.Now()
			}
			f.problems = append(f.problems, FullTurn{At: at.UTC().Format("2006-01-02T15:04:05.000Z"), Calls: s.calls, Call: c.id,
				Voice: t.voice, Result: result, Problem: problem, WaitMs: wait, SttReplyMs: reply, TtsFirstMs: first,
				WordErrs: errs, Words: words, Said: t.said, Heard: t.heard})
		}
	})
}

// listen is the caller's turn: a pause on the Call simulation, a real caller line on a full call.
func (p *SimPhase) listen(ctx context.Context, conn *simConn, caller *fullCaller, d time.Duration, deadline time.Time) string {
	if caller != nil {
		return caller.answer(ctx, conn, deadline)
	}
	return conn.listen(ctx, d, deadline)
}

// verdict judges a step the way its page does.
func (p *SimPhase) verdict(s *simStep) (bool, []string) {
	if p.full != nil {
		return p.full.verdict(s)
	}
	return s.verdict(p.Opts)
}

// window notes the STT upload at the start and end of a step's measuring time.
func (p *SimPhase) window(s *simStep, start bool) {
	if p.full == nil || s.full == nil {
		return
	}
	if start {
		s.full.sentStart = p.full.stt.sent.Load()
	} else {
		s.full.sentEnd = p.full.stt.sent.Load()
	}
}

// ------------------------------------------------------------------- the run

// FullSim is one full call simulation: the caller lines are made first, then the calls run.
type FullSim struct {
	cs    *CallSim
	phase *SimPhase
	voice CallerVoice
	lines []string
	opts  FullOptions

	mu        sync.Mutex
	preparing bool
	prep      SttPrep
	summary   []string
}

type FullSttInfo struct {
	Host  string `json:"host"`
	Model string `json:"model"`
	Rate  int    `json:"rate"`
}

type FullSnapshot struct {
	SimSnapshot
	Prep    *SttPrep    `json:"prep,omitempty"`
	Stt     FullSttInfo `json:"stt"`
	Full    FullOptions `json:"full"`
	Lines   int         `json:"lines"`
	Voice   string      `json:"voice"` // who spoke the caller lines
	Summary []string    `json:"summary"`
}

func newFullSim(phase *SimPhase, opts SimOptions, full FullOptions, voice CallerVoice, lines []string, outputs string) *FullSim {
	return &FullSim{cs: newCallSim([]*SimPhase{phase}, opts, outputs), phase: phase, voice: voice, lines: lines, opts: full,
		preparing: true, prep: SttPrep{Total: len(lines)}}
}

func (s *FullSim) Running() bool { return s.cs.Running() }

func (s *FullSim) Run() {
	cs, p := s.cs, s.phase
	defer cs.cancel()
	clips, err := makeClips(cs.ctx, filepath.Join(cs.outputs, "stt_clips"), s.voice, s.lines, func(done int) {
		s.mu.Lock()
		s.prep.Done = max(s.prep.Done, done)
		s.mu.Unlock()
	})
	s.mu.Lock()
	s.preparing = false
	if err != nil && cs.ctx.Err() == nil {
		s.prep.Error = "Could not make the caller lines: " + err.Error()
		log.Printf("full call simulation: %s", s.prep.Error)
	}
	s.mu.Unlock()
	if err != nil || cs.ctx.Err() != nil {
		p.mu.Lock()
		p.status = "skipped"
		for _, st := range p.steps {
			st.status = "skipped"
		}
		p.mu.Unlock()
	} else {
		p.full.stt.setClips(clips)
		p.run(cs.ctx)
	}
	cs.mu.Lock()
	cs.finishedAt = time.Now()
	cs.mu.Unlock()
	summary := fullSummary(p.snapshot(), s.opts, cs.opts.MaxWaitMs)
	s.mu.Lock()
	s.summary = summary
	s.mu.Unlock()
	report := s.saveReport()
	cs.mu.Lock()
	cs.report, cs.running = report, false
	cs.mu.Unlock()
}

func (s *FullSim) Snapshot() FullSnapshot {
	out := FullSnapshot{SimSnapshot: s.cs.Snapshot(), Full: s.opts, Lines: len(s.lines), Voice: providerNames[s.voice.Provider]}
	st := s.phase.full.stt
	out.Stt = FullSttInfo{Host: st.host(), Model: st.t.Model, Rate: st.rate}
	s.mu.Lock()
	if s.preparing || s.prep.Error != "" {
		prep := s.prep
		out.Prep = &prep
		out.TimeLeft = nil
	}
	out.Summary = append([]string{}, s.summary...)
	s.mu.Unlock()
	return out
}

func (s *FullSim) turns() []FullTurn {
	f := s.phase.full
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FullTurn{}, f.problems...)
}

// saveReport writes the results. Keys only ever travel in headers, so none can end up in it.
func (s *FullSim) saveReport() string {
	snap := s.Snapshot()
	snap.Running = false
	data, _ := json.MarshalIndent(struct {
		FullSnapshot
		CallerLines []string   `json:"callerLines"`
		Turns       []FullTurn `json:"turnsToCheck"`
	}{snap, s.lines, s.turns()}, "", "  ")
	dir := filepath.Join(s.cs.outputs, "loadtests")
	name := s.cs.startedAt.Format("2006-01-02_150405") + "_fullcall.json"
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, name), data, 0o644)
	}
	if err != nil {
		log.Printf("could not save full call simulation report: %v", err)
		return ""
	}
	return "loadtests/" + name
}

// ------------------------------------------------------------------- HTTP

type fullRequest struct {
	Sim   simRequest  `json:"sim"`
	Full  FullOptions `json:"full"`
	Stt   SttTarget   `json:"stt"`
	Voice CallerVoice `json:"voice"`
	Lines []string    `json:"lines"`
}

func (r *fullRequest) build() (*SimPhase, []string, error) {
	if err := r.Full.validate(); err != nil {
		return nil, nil, err
	}
	if len(r.Sim.Phases) != 1 || r.Sim.Phases[0].Provider != "chatterbox" {
		return nil, nil, errors.New("The full call simulation uses your own voice (Chatterbox) and your own STT")
	}
	r.Sim.Options.SingleCall, r.Sim.Options.BargePct = false, 0 // nobody talks over the bot
	phases, err := r.Sim.build()
	if err != nil {
		return nil, nil, err
	}
	lines := nonBlank(r.Lines)
	if len(lines) < 10 {
		return nil, nil, errors.New("The full call simulation needs at least 10 caller lines (callerLines in test_cases.json)")
	}
	if len(lines) > 500 {
		return nil, nil, errors.New("Use at most 500 caller lines")
	}
	if _, ok := providerNames[r.Voice.Provider]; !ok {
		return nil, nil, fmt.Errorf("Unknown caller voice '%s'", r.Voice.Provider)
	}
	r.Stt.Provider, r.Stt.Steps = "own", []int{1}
	sp, err := newSttPhase(r.Stt, SttOptions{CommitMs: r.Full.CommitMs, MaxReplyMs: r.Full.SttMaxReplyMs})
	if err != nil {
		return nil, nil, err
	}
	p := phases[0]
	p.full = &fullSide{stt: sp, opts: r.Full}
	sp.onError = func(msg string) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if s := p.watched; s != nil {
			s.addError("Speech-to-text: " + msg)
		}
	}
	for _, st := range p.steps {
		st.full = &fullStats{}
	}
	return p, lines, nil
}

func (a *App) currentFull() *FullSim { a.loadMu.Lock(); defer a.loadMu.Unlock(); return a.full }

func (a *App) handleFullStatus(w http.ResponseWriter, r *http.Request) {
	if s := a.currentFull(); s != nil {
		writeJSON(w, 200, s.Snapshot())
		return
	}
	writeJSON(w, 200, FullSnapshot{SimSnapshot: SimSnapshot{Phases: []SimPhaseSnapshot{}}, Summary: []string{}})
}

func (a *App) handleFullStop(w http.ResponseWriter, r *http.Request) {
	if s := a.currentFull(); s != nil {
		s.cs.cancel()
	}
	a.handleFullStatus(w, r)
}

func (a *App) handleFullTurns(w http.ResponseWriter, r *http.Request) {
	turns := []FullTurn{}
	if s := a.currentFull(); s != nil {
		turns = s.turns()
	}
	writeJSON(w, 200, map[string]any{"turns": turns})
}

func (a *App) handleFullStart(w http.ResponseWriter, r *http.Request) {
	var req fullRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "Request body must be JSON"})
		return
	}
	p, lines, err := req.build()
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	a.loadMu.Lock()
	busy := a.busyLocked()
	a.loadMu.Unlock()
	if busy != "" { // don't send the voice check into a test that is being measured
		writeJSON(w, 409, map[string]any{"error": busy})
		return
	}
	if p.checkFirst {
		if err := p.checkVoices(r.Context()); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
	}
	a.loadMu.Lock()
	if msg := a.busyLocked(); msg != "" {
		a.loadMu.Unlock()
		writeJSON(w, 409, map[string]any{"error": msg})
		return
	}
	s := newFullSim(p, req.Sim.Options, req.Full, req.Voice, lines, a.outputs)
	a.full = s
	a.loadMu.Unlock()
	go s.Run()
	writeJSON(w, 200, s.Snapshot())
}
