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
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Call simulation: holds N phone calls open at once and raises N step by step.
//
// Every call lasts MinCallS-MaxCallS seconds. The agent speaks a line, the caller answers, and so on,
// with turn lengths chosen so the agent talks TalkPct of the time. When a call ends another replaces
// it, so N stays constant. A step passes when callers would have been happy with it (see verdict).

const (
	maxFailedPct       = 1.0 // more than this share of failed lines or calls fails a step
	minSingleCallLines = 100 // a one-call check on fewer lines says too little
)

type SimOptions struct {
	MinCallS   float64 `json:"minCallS"`
	MaxCallS   float64 `json:"maxCallS"`
	TalkPct    float64 `json:"talkPct"`   // share of the call the agent is speaking
	MaxWaitMs  float64 `json:"maxWaitMs"` // first audio later than this is "late"
	GoodPct    float64 `json:"goodPct"`   // lines that must start on time and play without gaps
	RampS      float64 `json:"rampS"`     // time over which each step's extra calls are started
	HoldS      float64 `json:"holdS"`     // measuring time per step
	BargePct   float64 `json:"bargePct"`  // lines the caller interrupts
	Fresh      bool    `json:"fresh"`     // defeat the server's phrase cache
	StopOnFail bool    `json:"stopOnFail"`
	SingleCall bool    `json:"singleCall"` // one-call check: every line once on one connection, no barge-in

	// Match live app: Chatterbox calls connect, speak and ask for lines as the live voice app does (see
	// liveapp.go). When it is off, these are all zero.
	LiveApp     bool    `json:"liveApp"`
	AudioRate   int     `json:"audioRate"`   // Hz, 16-bit
	RingS       float64 `json:"ringS"`       // average ringing time, with a session already open
	AnsweredPct float64 `json:"answeredPct"` // the other calls ring, then end
	Fillers     int     `json:"fillers"`     // short lines asked for over HTTP when a call is answered
	HTTPPct     float64 `json:"httpPct"`     // replies made over HTTP; greetings always are
}

func (o SimOptions) validate() error {
	switch {
	case o.MinCallS < 5 || o.MaxCallS < o.MinCallS || o.MaxCallS > 3600:
		return errors.New("Call length must be 5-3600 seconds, shortest first")
	case o.TalkPct < 10 || o.TalkPct > 95:
		return errors.New("Agent talk time must be 10-95%")
	case o.MaxWaitMs < 50 || o.MaxWaitMs > 10000:
		return errors.New("Longest acceptable wait must be 50-10000 ms")
	case o.GoodPct < 50 || o.GoodPct > 100:
		return errors.New("Good lines needed must be 50-100%")
	case o.RampS < 0 || o.RampS > 600:
		return errors.New("Ramp-up must be 0-600 seconds")
	case o.HoldS < 30 || o.HoldS > 3600:
		return errors.New("Measuring time per step must be 30-3600 seconds")
	case o.BargePct < 0 || o.BargePct > 100:
		return errors.New("Barge-in must be 0-100%")
	}
	if !o.LiveApp {
		return nil
	}
	switch {
	case !slices.Contains([]int{8000, 16000, 24000}, o.AudioRate):
		return errors.New("Live app audio must be 8000, 16000 or 24000 Hz")
	case o.RingS < 0 || o.RingS > 60:
		return errors.New("Ringing time must be 0-60 seconds")
	case o.AnsweredPct < 5 || o.AnsweredPct > 100:
		return errors.New("Calls answered must be 5-100%")
	case o.Fillers < 0 || o.Fillers > 30:
		return errors.New("Fillers per call must be 0-30")
	case o.HTTPPct < 0 || o.HTTPPct > 100:
		return errors.New("Replies over HTTP must be 0-100%")
	}
	return nil
}

type simStep struct {
	calls   int
	status  string // waiting, ramping, measuring, finishing, passed, failed, stopped, skipped
	reasons []string

	voiceNames  []string // every voice this step should use
	voices      map[string]*voiceStats
	planned     int // one-call check: how many lines the call should speak
	trace       []LineTrace
	pending     int // lines and call attempts that began in the window and haven't finished
	attempts    int // calls that tried to connect
	callsFailed int // couldn't connect, or dropped
	lines       int
	good        int
	late        int
	gappy       int
	linesFailed int
	cached      int
	bargeIns    int
	gapTotal    time.Duration
	talk, cycle time.Duration
	first       []int64
	noNet       []int64 // first audio without the network to this PC
	netLate     int     // lines late only because of the network to this PC
	gapsBetween int     // lines with a gap between sentences
	serverFirst []int64
	connect     []int64
	stopMs      []int64
	pingMs      []int64
	heard       map[int64]bool // call id -> something went wrong in it
	openSum     float64
	openSamples int
	openPeak    int64
	errors      map[string]int
	start, end  time.Time
	rampStart   time.Time

	moves      map[string]int // why the live app would have moved calls to Deepgram -> lines
	movedCalls map[int64]bool
	slowStops  int // interruptions after which the live app would have replaced the connection
	incomplete int // lines with a warning that some of their speech is missing
	callCauses map[string]int

	sessionsPeak int64 // most sessions at once, with those of ringing calls
	aheadLines   int   // lines asked for over HTTP, ahead of being said
	aheadFailed  int
	aheadFirst   []int64
	aheadCauses  map[string]int
	saidLive     int // lines that weren't ready over HTTP in time, so the call's connection said them
	records

	full *fullStats // full call simulation only
}

type SimStepSnapshot struct {
	Calls         int               `json:"calls"`
	Status        string            `json:"status"`
	Reasons       []string          `json:"reasons"`
	OpenAvg       float64           `json:"openAvg"`
	OpenPeak      int64             `json:"openPeak"`
	Attempts      int               `json:"attempts"`
	CallsFailed   int               `json:"callsFailed"`
	CallsHeard    int               `json:"callsHeard"`
	CallsAffected int               `json:"callsAffected"`
	Lines         int               `json:"lines"`
	Planned       int               `json:"planned"`
	Good          int               `json:"good"`
	Late          int               `json:"late"`
	Gappy         int               `json:"gappy"`
	LinesFailed   int               `json:"linesFailed"`
	Cached        int               `json:"cached"`
	BargeIns      int               `json:"bargeIns"`
	GapTotalMs    int64             `json:"gapTotalMs"`
	TalkPct       *float64          `json:"talkPct"`
	LinesPerS     *float64          `json:"linesPerS"`
	MeasuredS     float64           `json:"measuredS"`
	FirstMs       map[string]int64  `json:"firstMs"`
	NoNetMs       map[string]int64  `json:"withoutNetworkMs"`
	NetworkLate   int               `json:"networkLate"` // late only because of the network to this PC: not counted as late
	GapsBetween   int               `json:"gapsBetween"`
	ServerFirstMs map[string]int64  `json:"serverFirstMs"`
	ConnectMs     map[string]int64  `json:"connectMs"`
	StopMs        map[string]int64  `json:"stopMs"`
	PingMs        map[string]int64  `json:"pingMs"`
	Voices        []VoiceSnapshot   `json:"voices"`
	MovedLines    int               `json:"movedLines"`
	MovedCalls    int               `json:"movedCalls"`
	SlowStops     int               `json:"slowStops"`
	Incomplete    int               `json:"incomplete"`
	SessionsPeak  int               `json:"sessionsPeak"`
	AheadLines    int               `json:"aheadLines"`
	AheadFailed   int               `json:"aheadFailed"`
	AheadFirstMs  map[string]int64  `json:"aheadFirstMs"`
	SaidLive      int               `json:"saidLive"`
	Errors        [][2]any          `json:"errors"`
	Full          *FullStepSnapshot `json:"full,omitempty"`
}

// SimPhase is one provider's run through all its steps.
type SimPhase struct {
	Provider string
	Protocol string
	Config   ProviderConfig
	Openers  []string // first line of a call
	Lines    []string // everything after it
	Opts     SimOptions
	header   http.Header
	setup    string // changes with the server or the lines, so only like runs are compared

	voices     []simVoice // never empty
	checkFirst bool       // voices were chosen for this run: check them with the server before starting
	voiceNote  string     // why the voices couldn't be checked, if they couldn't
	nextVoice  atomic.Int64

	live           bool // Match live app
	bytesPerSecond int  // of audio; 0 = simBytesPerSecond
	speechURL      string
	nextUnanswered atomic.Int64
	ringing        atomic.Int64
	wg             sync.WaitGroup // everything the run started

	mu      sync.Mutex
	status  string // waiting, running, done, stopped, skipped
	steps   []*simStep
	current *simStep // the step being measured, nil while ramping or finishing
	watched *simStep // the same, but until its last line has finished: pings and pauses of this PC go here
	open    atomic.Int64
	nextID  atomic.Int64

	full *fullSide // full call simulation: each call also has a caller line to the speech-to-text
}

type SimPhaseSnapshot struct {
	Provider  string            `json:"provider"`
	Name      string            `json:"name"`
	Protocol  string            `json:"protocol"`
	Voices    []string          `json:"voices"`
	VoiceNote string            `json:"voiceNote"`
	Setup     string            `json:"setup"`
	Status    string            `json:"status"`
	OpenNow   int64             `json:"openNow"`
	Passed    int               `json:"passed"`   // most calls that passed, 0 if none
	FailedAt  int               `json:"failedAt"` // first step that failed, 0 if none
	Steps     []SimStepSnapshot `json:"steps"`
}

func newSimPhase(provider, protocol string, cfg ProviderConfig, openers, lines []string, calls []int, opts SimOptions) (*SimPhase, error) {
	target, header, err := streamTarget(provider, protocol, cfg)
	if err != nil {
		return nil, err
	}
	voices, err := callVoices(target, protocol, nil)
	if err != nil {
		return nil, err
	}
	p := &SimPhase{Provider: provider, Protocol: protocol, Config: cfg, Openers: openers, Lines: lines,
		Opts: opts, voices: voices, header: header, setup: setupID(target, openers, lines), status: "waiting"}
	calls = slices.Clone(calls)
	slices.Sort(calls)
	for _, n := range slices.Compact(calls) {
		p.steps = append(p.steps, &simStep{calls: n, status: "waiting", voiceNames: p.voiceNames(),
			heard: map[int64]bool{}, errors: map[string]int{}, callCauses: map[string]int{}})
	}
	return p, nil
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

func between(lo, hi float64) float64 { return lo + rand.Float64()*(hi-lo) }

// ------------------------------------------------------------------- recording

// begin ties something to the step being measured. It is counted in that step even if it only
// finishes later, so slow results can't slip out of the measurement.
func (p *SimPhase) begin() *simStep {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current != nil {
		p.current.pending++
	}
	return p.current
}

// finish records the outcome of something begun in step (nil: not measured).
func (p *SimPhase) finish(step *simStep, record func(*simStep)) {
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

func (s *simStep) addError(msg string) {
	if len(msg) > 200 {
		msg = msg[:200]
	}
	s.errors[msg]++
}

// addLine counts a line and says whether it was good: on time, no gaps and no error.
func (s *simStep) addLine(callID int64, r lineResult, turn time.Duration, o SimOptions) bool {
	s.lines++
	for _, w := range r.warnings {
		s.addError(w)
	}
	if r.cached {
		s.cached++
	}
	late := r.late(o)
	if r.started {
		s.first = append(s.first, r.first.Milliseconds())
		s.noNet = append(s.noNet, r.wait().Milliseconds())
	}
	if r.lateFromHere(o) {
		s.netLate++
	}
	if r.gapsBetween > 0 {
		s.gapsBetween++
	}
	if r.serverFirst >= 0 {
		s.serverFirst = append(s.serverFirst, r.serverFirst)
	}
	if r.pingUs > 0 {
		s.pingMs = append(s.pingMs, (r.pingUs+500)/1000)
	}
	if r.move != "" {
		s.addMove(callID, r.move)
	}
	if r.slowStop {
		s.slowStops++
	}
	if r.stopMeasured {
		s.bargeIns++
		s.stopMs = append(s.stopMs, r.stopped.Milliseconds())
	}
	if late {
		s.late++
	}
	if r.gaps > 0 {
		s.gappy++
		s.gapTotal += r.gapTotal
	}
	ok := false
	if r.incomplete != "" {
		s.incomplete++
	}
	if msg := r.problem(); msg != "" {
		s.linesFailed++
		if r.err != "" { // a warning is already listed
			s.addError(msg)
		}
	} else {
		ok = !late && r.gaps == 0
		s.talk += r.played
		s.cycle += r.first + r.played + r.gapTotal + turn
	}
	if ok {
		s.good++
	}
	s.heard[callID] = s.heard[callID] || !ok
	return ok
}

// verdict decides whether callers would have been happy with this step, and says why if not.
func (s *simStep) verdict(o SimOptions) (bool, []string) {
	var why []string
	pct := func(n, of int) float64 { return 100 * float64(n) / float64(max(of, 1)) }
	if s.lines == 0 {
		why = append(why, "No line was spoken, so there is nothing to judge")
	} else if g := pct(s.good, s.lines); g < o.GoodPct {
		why = append(why, fmt.Sprintf("Only %.1f%% of lines started within %g ms (leaving out the network to this PC) and played without gaps (needs %g%%): %d late, %d with gaps, %d failed",
			g, o.MaxWaitMs, o.GoodPct, s.late, s.gappy, s.linesFailed))
	}
	if s.planned > 0 && s.lines < s.planned {
		why = append(why, fmt.Sprintf("The call ended after %d of %d lines", s.lines, s.planned))
	}
	if missing := s.missingVoices(); s.lines > 0 && len(missing) > 0 {
		why = append(why, fmt.Sprintf("No lines were measured for %d of %d voices: %s",
			len(missing), len(s.voiceNames), strings.Join(missing, ", ")))
	}
	if f := pct(s.linesFailed, s.lines); s.lines > 0 && f > maxFailedPct {
		why = append(why, fmt.Sprintf("%.1f%% of lines failed (limit %g%%)", f, maxFailedPct))
	}
	if f := pct(s.callsFailed, max(s.attempts, len(s.heard))); f > maxFailedPct {
		why = append(why, fmt.Sprintf("%d calls could not connect or were dropped (%.1f%%, limit %g%%)", s.callsFailed, f, maxFailedPct))
	}
	if s.openSamples > 0 {
		if avg := s.openSum / float64(s.openSamples); avg < 0.95*float64(s.calls) {
			why = append(why, fmt.Sprintf("Only %.0f of %d calls were open on average, so the target was never reached", avg, s.calls))
		}
	}
	return len(why) == 0, why
}

// ------------------------------------------------------------------- calls

// slot is one phone line: as soon as a call ends, the next one starts.
func (p *SimPhase) slot(ctx context.Context) {
	if p.live {
		p.liveSlot(ctx)
		return
	}
	for ctx.Err() == nil {
		if wait := p.call(ctx); !sleepCtx(ctx, wait) {
			return
		}
	}
}

// call runs one call from connect to hang-up. It returns how long to wait before dialling again.
func (p *SimPhase) call(ctx context.Context) time.Duration {
	conn, wait := p.connect(ctx, p.pickVoice())
	if conn == nil {
		return wait
	}
	return p.talk(ctx, conn, time.Now().Add(p.callLength()))
}

func (p *SimPhase) callLength() time.Duration {
	return seconds(between(p.Opts.MinCallS, p.Opts.MaxCallS))
}

// talk is an answered call, from its greeting to its hang-up.
func (p *SimPhase) talk(ctx context.Context, conn *simConn, deadline time.Time) time.Duration {
	p.open.Add(1)
	defer p.open.Add(-1)
	order := rand.Perm(len(p.Lines))
	next := func(n int) (string, bool) {
		if n == 0 {
			return p.Openers[rand.IntN(len(p.Openers))], true
		}
		return p.Lines[order[(n-1)%len(order)]], true
	}
	if p.full != nil {
		return p.fullTalk(ctx, conn, next, deadline)
	}
	return p.converse(ctx, conn, next, deadline, p.Opts.BargePct, nil)
}

// oneCall is the one-call check: a greeting, then every other line once in random order, all on one
// connection that stays open throughout. Nothing is cut short, so every line gives a full timeline.
func (p *SimPhase) oneCall(ctx context.Context, step *simStep) {
	script := []string{p.Openers[rand.IntN(len(p.Openers))]}
	for _, i := range rand.Perm(len(p.Lines)) {
		script = append(script, p.Lines[i])
	}
	p.mu.Lock()
	step.planned, step.status, step.start, p.current, p.watched = len(script), "measuring", time.Now(), step, step
	p.mu.Unlock()

	conn, _ := p.connect(ctx, p.pickVoice())
	if conn == nil {
		return
	}
	p.open.Add(1)
	defer p.open.Add(-1)
	p.mu.Lock()
	step.openSum, step.openSamples, step.openPeak = 1, 1, 1
	p.mu.Unlock()
	conn.ping(ctx)
	next := func(n int) (string, bool) {
		if n >= len(script) {
			return "", false
		}
		return script[n], true
	}
	p.converse(ctx, conn, next, time.Now().Add(24*time.Hour), 0, nil)
}

// connect dials one call with the given voice and records how that went. Without a connection it
// returns how long to wait.
func (p *SimPhase) connect(ctx context.Context, voice simVoice) (*simConn, time.Duration) {
	step := p.begin()
	dialled := time.Now()
	conn, err := dialSim(ctx, voice.target, p.header, p.Protocol, p.Config.Insecure)
	if ctx.Err() != nil {
		p.finish(step, nil)
		if conn != nil {
			conn.drop()
		}
		return nil, 0
	}
	if err != nil {
		p.finish(step, func(s *simStep) {
			s.attempts++
			s.callsFailed++
			s.voice(voice.name).callsFailed++
			s.callCauses[failureCause(err.Error())]++
			s.addError(err.Error())
		})
		// Respect Retry-After, and never hammer a server that is turning calls away.
		wait := 2 * time.Second
		var de *dialError
		if errors.As(err, &de) {
			wait = min(max(wait, de.retryAfter), 30*time.Second)
		}
		return nil, wait
	}
	connected := time.Since(dialled)
	conn.voice, conn.target, conn.onPing = voice.name, voice.target, p.addPing
	conn.live, conn.bytesPerSecond = p.live, p.bytesPerSecond
	p.finish(step, func(s *simStep) {
		s.attempts++
		s.connect = append(s.connect, connected.Milliseconds())
		if conn.serverVoice != "" && voice.name != "" && !strings.EqualFold(conn.serverVoice, voice.name) {
			s.addError(fmt.Sprintf("Warning: asked for voice %s, but the server says it used %s", voice.name, conn.serverVoice))
		}
	})
	return conn, 0
}

// converse holds the conversation until the lines run out, the deadline passes or something breaks.
// It always ends the connection. On a full call, caller is the caller's line to the speech-to-text.
func (p *SimPhase) converse(ctx context.Context, conn *simConn, next func(int) (string, bool),
	deadline time.Time, bargePct float64, caller *fullCaller) time.Duration {
	id := p.nextID.Add(1)
	if caller != nil {
		caller.id = id
	}
	moment := momentFirst
	// The caller's turn: sized so the agent ends up talking TalkPct of the time, varied +-30%.
	turnAfter := func(played time.Duration) time.Duration {
		return time.Duration(float64(played) * (100 - p.Opts.TalkPct) / p.Opts.TalkPct * between(0.7, 1.3))
	}
	var web *liveCall
	if p.live {
		web = p.newLiveCall(ctx, conn.voice)
		defer web.end()
	}
	if conn.pingUs.Load() == 0 {
		// Every later line has a ping from the caller's turn before it. Without this one the first line would be judged
		// with the network to this PC still in it (its pingMs was empty and withoutNetworkMs equal to waitMs).
		conn.ping(ctx)
	}
	for n := 0; ; n++ {
		text, more := next(n)
		if !more {
			conn.hangUp()
			return 0
		}
		text = p.fresh(text)
		// On a full call, replies to the caller always go through the call's connection, so their wait is measured.
		if web != nil && (n == 0 || caller == nil && rand.Float64()*100 < p.Opts.HTTPPct) {
			if played, ok := web.say(ctx, text, n == 0); ok {
				moment = momentOther
				if wait, over := p.afterTurn(conn, id, p.listen(ctx, conn, caller, turnAfter(played), deadline)); over {
					return wait
				}
				continue
			}
			if ctx.Err() != nil {
				conn.drop()
				return 0
			}
		}
		var bargeAfter time.Duration
		if rand.Float64()*100 < bargePct {
			bargeAfter = seconds(between(0.8, 2.5))
		}

		step := p.begin()
		r := conn.speak(ctx, text, bargeAfter, deadline)
		if r.cancelled {
			p.finish(step, nil)
			conn.drop()
			return 0
		}
		turn := turnAfter(r.played)
		p.finish(step, func(s *simStep) {
			s.addVoiceLine(conn.voice, id, r, s.addLine(id, r, turn, p.Opts), p.Opts)
			trace := newLineTrace(r, conn.session, id, n+1, text, p.Opts)
			trace.Voice = conn.voice
			s.addTrace(trace, p.Opts.SingleCall)
			s.addRecord(r, id, conn.voice, trace.SpokenChars, moment, p.Opts)
		})
		if caller != nil {
			caller.replied(r)
		}
		moment = momentOther
		if r.interrupted {
			moment = momentAfterCut
		}
		if r.err != "" {
			conn.drop()
			return time.Second
		}
		if r.hungUp {
			conn.hangUp()
			return 0
		}
		if r.replace { // while the caller talks, as in the live app
			began, old := time.Now(), conn
			p.wg.Add(1)
			go func() { defer p.wg.Done(); old.hangUp() }()
			replacement, wait := p.connect(ctx, simVoice{old.voice, old.target})
			if replacement == nil {
				return max(wait, time.Second)
			}
			conn, turn = replacement, turn-time.Since(began)
		}
		if wait, over := p.afterTurn(conn, id, p.listen(ctx, conn, caller, turn, deadline)); over {
			return wait
		}
	}
}

// afterTurn ends the call if the caller's turn did. It returns how long to wait before dialling again.
func (p *SimPhase) afterTurn(conn *simConn, id int64, outcome string) (time.Duration, bool) {
	switch outcome {
	case "":
		return 0, false
	case "hangup":
		conn.hangUp()
		return 0, true
	case "stop":
		conn.drop()
		return 0, true
	}
	p.finish(p.begin(), func(s *simStep) {
		s.callsFailed++
		s.voice(conn.voice).callsFailed++
		s.callCauses[failureCause(outcome)]++
		s.addError(outcome)
		s.heard[id] = true
	})
	conn.drop()
	return time.Second, true
}

// fresh makes a line the server can't have saved.
func (p *SimPhase) fresh(text string) string {
	if !p.Opts.Fresh || p.Provider == "deepgram" {
		return text
	}
	return fmt.Sprintf("[[seed: %d]] %s", 1+rand.IntN(math.MaxInt32-1), text)
}

// ------------------------------------------------------------------- steps

func (p *SimPhase) setStatus(step *simStep, status string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	step.status = status
}

func (p *SimPhase) run(parent context.Context) {
	name := providerNames[p.Provider]
	ctx, cancel := context.WithCancel(parent)
	p.mu.Lock()
	p.status = "running"
	p.mu.Unlock()

	p.wg.Add(1)
	go func() { defer p.wg.Done(); p.watchPC(ctx) }()

	slots, failed := 0, false
	for _, step := range p.steps {
		if failed && p.Opts.StopOnFail {
			p.setStatus(step, "skipped")
			continue
		}
		log.Printf("call simulation: %s: %d calls", name, step.calls)

		if p.Opts.SingleCall {
			p.oneCall(ctx, step)
		} else {
			// 1. Ramp: spread the extra calls out, as a dialler does. Calls already open keep going.
			p.mu.Lock()
			step.status, step.rampStart = "ramping", time.Now()
			p.mu.Unlock()
			extra := step.calls - slots
			gap := seconds(p.Opts.RampS / float64(max(extra, 1)))
			for ; slots < step.calls && ctx.Err() == nil; slots++ {
				p.wg.Add(1)
				go func() { defer p.wg.Done(); p.slot(ctx) }()
				sleepCtx(ctx, gap)
			}
			if p.live {
				p.waitForAnswers(ctx, step.calls)
			}

			// 2. Hold and measure.
			p.mu.Lock()
			step.status, step.start, p.current, p.watched = "measuring", time.Now(), step, step
			p.window(step, true)
			p.mu.Unlock()
			for end := step.start.Add(seconds(p.Opts.HoldS)); time.Now().Before(end); {
				if !sleepCtx(ctx, min(250*time.Millisecond, time.Until(end))) {
					break
				}
				open := p.open.Load()
				p.mu.Lock()
				step.openSum += float64(open)
				step.openSamples++
				step.openPeak = max(step.openPeak, open)
				step.sessionsPeak = max(step.sessionsPeak, open+p.ringing.Load())
				p.mu.Unlock()
			}
		}

		// 3. Stop counting new lines but keep the load on until every measured line has finished.
		p.mu.Lock()
		step.status, step.end, p.current = "finishing", time.Now(), nil
		p.window(step, false)
		p.mu.Unlock()
		for ctx.Err() == nil {
			p.mu.Lock()
			pending := step.pending
			p.mu.Unlock()
			if pending == 0 {
				break
			}
			sleepCtx(ctx, 50*time.Millisecond)
		}

		p.mu.Lock()
		p.watched = nil
		if ctx.Err() != nil {
			step.status = "stopped"
		} else if ok, why := p.verdict(step); ok {
			step.status = "passed"
		} else {
			step.status, step.reasons, failed = "failed", why, true
		}
		status := step.status
		p.mu.Unlock()
		log.Printf("call simulation: %s: %d calls %s", name, step.calls, status)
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

func topErrors(m map[string]int, limit int) [][2]any {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(a, b int) bool {
		return m[keys[a]] > m[keys[b]] || m[keys[a]] == m[keys[b]] && keys[a] < keys[b]
	})
	out := [][2]any{}
	for _, k := range keys[:min(len(keys), limit)] {
		out = append(out, [2]any{k, m[k]})
	}
	return out
}

func (s *simStep) snapshot() SimStepSnapshot {
	out := SimStepSnapshot{
		Calls: s.calls, Status: s.status, Reasons: append([]string{}, s.reasons...),
		OpenPeak: s.openPeak, Attempts: s.attempts, CallsFailed: s.callsFailed, CallsHeard: len(s.heard),
		Lines: s.lines, Good: s.good, Late: s.late, Gappy: s.gappy, LinesFailed: s.linesFailed,
		Cached: s.cached, BargeIns: s.bargeIns, GapTotalMs: s.gapTotal.Milliseconds(),
		FirstMs: percentiles(s.first), NoNetMs: percentiles(s.noNet), NetworkLate: s.netLate, GapsBetween: s.gapsBetween,
		ServerFirstMs: percentiles(s.serverFirst),
		ConnectMs: percentiles(s.connect), StopMs: percentiles(s.stopMs), PingMs: percentiles(s.pingMs), Planned: s.planned,
		Voices: s.voiceSnapshots(), MovedCalls: len(s.movedCalls), SlowStops: s.slowStops, Incomplete: s.incomplete,
		SessionsPeak: int(s.sessionsPeak), AheadLines: s.aheadLines, AheadFailed: s.aheadFailed,
		AheadFirstMs: percentiles(s.aheadFirst), SaidLive: s.saidLive, Errors: topErrors(s.errors, 8),
	}
	for _, n := range s.moves {
		out.MovedLines += n
	}
	for _, bad := range s.heard {
		if bad {
			out.CallsAffected++
		}
	}
	if s.openSamples > 0 {
		out.OpenAvg = *round1(s.openSum / float64(s.openSamples))
	}
	if s.cycle > 0 {
		out.TalkPct = round1(100 * float64(s.talk) / float64(s.cycle))
	}
	if !s.start.IsZero() {
		end := s.end
		if end.IsZero() {
			end = time.Now()
		}
		out.MeasuredS = *round1(end.Sub(s.start).Seconds())
		if out.MeasuredS > 1 {
			out.LinesPerS = round1(float64(s.lines) / out.MeasuredS)
		}
	}
	if s.full != nil {
		out.Full = s.full.snapshot(out.MeasuredS)
	}
	return out
}

func (p *SimPhase) snapshot() SimPhaseSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := SimPhaseSnapshot{Provider: p.Provider, Name: providerNames[p.Provider], Protocol: p.Protocol,
		Voices: p.voiceNames(), VoiceNote: p.voiceNote, Setup: p.setup, Status: p.status, OpenNow: p.open.Load()}
	for _, s := range p.steps {
		out.Steps = append(out.Steps, s.snapshot())
		if s.status == "passed" && out.FailedAt == 0 {
			out.Passed = s.calls // a pass above a failed step doesn't count
		}
		if s.status == "failed" && out.FailedAt == 0 {
			out.FailedAt = s.calls
		}
	}
	return out
}

// ------------------------------------------------------------------- whole run

// CallSim runs providers one after another.
type CallSim struct {
	phases     []*SimPhase
	opts       SimOptions
	ctx        context.Context
	cancel     context.CancelFunc
	outputs    string
	startedAt  time.Time
	mu         sync.Mutex
	running    bool
	finishedAt time.Time
	report     string
	analysis   *Analysis
}

type SimSnapshot struct {
	Running    bool               `json:"running"`
	Stopping   bool               `json:"stopping"`
	StartedAt  string             `json:"startedAt,omitempty"`
	FinishedAt *string            `json:"finishedAt"`
	Report     *string            `json:"report"`
	TimeLeft   *TimeLeft          `json:"timeLeft,omitempty"` // only while running
	Options    *SimOptions        `json:"options"`
	Phases     []SimPhaseSnapshot `json:"phases"`
}

func newCallSim(phases []*SimPhase, opts SimOptions, outputs string) *CallSim {
	ctx, cancel := context.WithCancel(context.Background())
	return &CallSim{phases: phases, opts: opts, ctx: ctx, cancel: cancel, outputs: outputs, startedAt: time.Now(), running: true}
}

func (s *CallSim) Running() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.running }

func (s *CallSim) Run() {
	defer s.cancel()
	for _, p := range s.phases {
		if s.ctx.Err() != nil {
			p.mu.Lock()
			p.status = "skipped"
			for _, st := range p.steps {
				st.status = "skipped"
			}
			p.mu.Unlock()
			continue
		}
		p.run(s.ctx)
	}
	s.mu.Lock()
	s.finishedAt = time.Now()
	s.mu.Unlock()
	analysis := s.analyse()
	s.mu.Lock()
	s.analysis = analysis
	s.mu.Unlock()
	report := s.saveReport()
	s.mu.Lock()
	s.report, s.running = report, false
	s.mu.Unlock()
}

func (s *CallSim) Snapshot() SimSnapshot {
	const layout = "2006-01-02T15:04:05"
	s.mu.Lock()
	out := SimSnapshot{Running: s.running, StartedAt: s.startedAt.Format(layout), Options: &s.opts}
	if !s.finishedAt.IsZero() {
		f := s.finishedAt.Format(layout)
		out.FinishedAt = &f
	}
	if s.report != "" {
		r := s.report
		out.Report = &r
	}
	s.mu.Unlock()
	out.Stopping = out.Running && s.ctx.Err() != nil
	out.TimeLeft = s.timeLeft(time.Now())
	for _, p := range s.phases {
		out.Phases = append(out.Phases, p.snapshot())
	}
	return out
}

func (s *CallSim) reportName() string { return s.startedAt.Format("2006-01-02_150405") + "_calls.json" }

// saveReport writes the results. Keys only ever travel in headers, so none can end up in it.
func (s *CallSim) saveReport() string {
	snap := s.Snapshot()
	snap.Running = false
	data, _ := json.MarshalIndent(struct {
		SimSnapshot
		Analysis *Analysis   `json:"analysis"`
		LineLog  []LineTrace `json:"lineLog"`
	}{snap, s.analysis, s.lineLog()}, "", "  ")
	dir := filepath.Join(s.outputs, "loadtests")
	name := s.reportName()
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, name), data, 0o644)
	}
	if err != nil {
		log.Printf("could not save call-simulation report: %v", err)
		return ""
	}
	return "loadtests/" + name
}

// ------------------------------------------------------------------- HTTP

type simRequest struct {
	Options SimOptions `json:"options"`
	Phases  []struct {
		Provider string         `json:"provider"`
		Protocol string         `json:"protocol"`
		Config   ProviderConfig `json:"config"`
		Openers  []string       `json:"openers"`
		Lines    []string       `json:"lines"`
		Steps    []int          `json:"steps"`
		Voices   []string       `json:"voices"` // Chatterbox: calls take these in turn; empty = the voice in the settings
	} `json:"phases"`
}

// nonBlank trims the texts and drops empty and repeated ones.
func nonBlank(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// build works on r itself, so that r.Options are the options the run uses.
func (r *simRequest) build() ([]*SimPhase, error) {
	// The one-call check is always the plain one, so its results can be compared.
	if o := &r.Options; !o.LiveApp || o.SingleCall {
		o.LiveApp, o.AudioRate, o.RingS, o.AnsweredPct, o.Fillers, o.HTTPPct = false, 0, 0, 0, 0, 0
	}
	if err := r.Options.validate(); err != nil {
		return nil, err
	}
	var phases []*SimPhase
	for _, ph := range r.Phases {
		name, ok := providerNames[ph.Provider]
		if !ok {
			return nil, fmt.Errorf("Unknown provider '%s'", ph.Provider)
		}
		if ph.Provider == "deepgram" {
			ph.Protocol = "deepgram"
		}
		live := r.Options.LiveApp && ph.Provider != "deepgram"
		if live {
			ph.Protocol = "sessions" // the only one the live app uses
		}
		if ph.Protocol != "sessions" && ph.Protocol != "deepgram" {
			return nil, fmt.Errorf("%s: unknown connection type '%s'", name, ph.Protocol)
		}
		openers, lines := nonBlank(ph.Openers), nonBlank(ph.Lines)
		if len(openers) == 0 || len(lines) == 0 {
			return nil, fmt.Errorf("%s: no test sentences to speak", name)
		}
		if r.Options.SingleCall {
			ph.Steps = []int{1}
			if total := len(lines) + 1; total < minSingleCallLines {
				return nil, fmt.Errorf("%s: the one-call check needs at least %d different lines, but there are only %d", name, minSingleCallLines, total)
			}
		}
		if len(ph.Steps) == 0 || len(ph.Steps) > 20 {
			return nil, fmt.Errorf("%s: enter 1-20 numbers of calls, e.g. 1, 10, 25", name)
		}
		for _, n := range ph.Steps {
			if n < 1 || n > 2000 {
				return nil, fmt.Errorf("%s: each number of calls must be 1-2000", name)
			}
		}
		p, err := newSimPhase(ph.Provider, ph.Protocol, ph.Config, openers, lines, ph.Steps, r.Options)
		if err != nil {
			return nil, err
		}
		// The one-call check is a single call, so it keeps the single voice from the settings.
		if voices := nonBlank(ph.Voices); len(voices) > 0 && ph.Provider != "deepgram" && !r.Options.SingleCall {
			if len(voices) > 50 {
				return nil, fmt.Errorf("%s: choose at most 50 voices", name)
			}
			if err := p.setVoices(voices); err != nil {
				return nil, err
			}
			p.checkFirst = true
		}
		if live {
			if err := p.setLive(); err != nil {
				return nil, err
			}
		}
		phases = append(phases, p)
	}
	if len(phases) == 0 {
		return nil, errors.New("Tick at least one provider for the call simulation")
	}
	return phases, nil
}

func (a *App) currentSim() *CallSim { a.loadMu.Lock(); defer a.loadMu.Unlock(); return a.sim }

func (a *App) handleSimStatus(w http.ResponseWriter, r *http.Request) {
	if s := a.currentSim(); s != nil {
		writeJSON(w, 200, s.Snapshot())
		return
	}
	writeJSON(w, 200, SimSnapshot{Phases: []SimPhaseSnapshot{}})
}

func (a *App) handleSimStop(w http.ResponseWriter, r *http.Request) {
	if s := a.currentSim(); s != nil {
		s.cancel()
	}
	a.handleSimStatus(w, r)
}

func (a *App) handleSimStart(w http.ResponseWriter, r *http.Request) {
	var req simRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "Request body must be JSON"})
		return
	}
	phases, err := req.build()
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
	for _, p := range phases {
		if p.checkFirst {
			if err := p.checkVoices(r.Context()); err != nil {
				writeJSON(w, 400, map[string]any{"error": err.Error()})
				return
			}
		}
	}
	a.loadMu.Lock()
	if msg := a.busyLocked(); msg != "" { // something else may have started during the check
		a.loadMu.Unlock()
		writeJSON(w, 409, map[string]any{"error": msg})
		return
	}
	s := newCallSim(phases, req.Options, a.outputs)
	a.sim = s
	a.loadMu.Unlock()
	go s.Run()
	writeJSON(w, 200, s.Snapshot())
}
