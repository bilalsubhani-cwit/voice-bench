package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// LLM call simulation: two LLMs talk on a phone call, each with its own script. The agent starts. Every
// line goes the way it would on a real call: the LLM writes it, the voice speaks it, the speech-to-text
// hears it, and what was heard goes to the other LLM. N calls at once, raised step by step.

const (
	convoFinishS  = 60.0 // a step's last lines finishing, for the time left
	maxConvoCalls = 300  // whole calls kept for reading
	convoLineMax  = 400  // characters of a line sent to the voice
	convoRules    = "This is a phone call and you can only speak. Write only the words you say out loud: no stage directions, no emojis, no lists, no name in front. Keep each turn to one or two short sentences. When the call is over, say goodbye and put [END] at the very end."
	convoHello    = "Hello?" // the person answering, before the agent's first line
)

type ConvoOptions struct {
	MaxLines   int     `json:"maxLines"` // lines in a call, both sides together
	MaxTokens  int     `json:"maxTokens"`
	MaxWaitMs  float64 `json:"maxWaitMs"` // one side stopping -> the other starting
	GoodPct    float64 `json:"goodPct"`
	MaxWerPct  float64 `json:"maxWerPct"`
	CommitMs   float64 `json:"commitMs"` // quiet after a line before asking the STT for the words (live: 300)
	RampS      float64 `json:"rampS"`
	HoldS      float64 `json:"holdS"`
	StopOnFail bool    `json:"stopOnFail"`
}

func (o ConvoOptions) validate() error {
	switch {
	case o.MaxLines < 2 || o.MaxLines > 60:
		return errors.New("Lines per call must be 2-60")
	case o.MaxTokens < 16 || o.MaxTokens > 2048:
		return errors.New("Longest line must be 16-2048 tokens")
	case o.MaxWaitMs < 200 || o.MaxWaitMs > 30000:
		return errors.New("Longest acceptable wait must be 200-30000 ms")
	case o.GoodPct < 50 || o.GoodPct > 100:
		return errors.New("Good lines needed must be 50-100%")
	case o.MaxWerPct < 1 || o.MaxWerPct > 100:
		return errors.New("Most words wrong must be 1-100%")
	case o.CommitMs < 100 || o.CommitMs > 3000:
		return errors.New("Wait before asking for the words must be 100-3000 ms")
	case o.RampS < 0 || o.RampS > 600:
		return errors.New("Ramp-up must be 0-600 seconds")
	case o.HoldS < 30 || o.HoldS > 3600:
		return errors.New("Measuring time per step must be 30-3600 seconds")
	}
	return nil
}

// ConvoSide is one of the two people on the call.
type ConvoSide struct {
	LLM    LLMTarget `json:"llm"`
	Script string    `json:"script"`
	Voice  string    `json:"voice"`
}

type convoStats struct {
	calls, callsFailed, callsEnded, goodbyes int
	turns, good, slow, noFinal, failed       int
	waitMs, sttMs, llmFirstMs, llmMs, ttsMs  []int64
	wordErrs, words                          int
}

type ConvoStepSnapshot struct {
	Calls        int              `json:"calls"`
	Status       string           `json:"status"`
	Reasons      []string         `json:"reasons"`
	OpenAvg      float64          `json:"openAvg"`
	CallsStarted int              `json:"callsStarted"`
	CallsFailed  int              `json:"callsFailed"`
	CallsEnded   int              `json:"callsEnded"`
	Goodbyes     int              `json:"goodbyes"`
	Turns        int              `json:"turns"`
	Good         int              `json:"good"`
	Slow         int              `json:"slow"`
	NoFinal      int              `json:"noFinal"`
	Failed       int              `json:"failed"`
	WaitMs       map[string]int64 `json:"waitMs"`
	SttMs        map[string]int64 `json:"sttMs"`
	LlmFirstMs   map[string]int64 `json:"llmFirstMs"`
	LlmMs        map[string]int64 `json:"llmMs"`
	TtsMs        map[string]int64 `json:"ttsMs"`
	WordErrPct   *float64         `json:"wordErrPct"`
	MeasuredS    float64          `json:"measuredS"`
	Errors       [][2]any         `json:"errors"`
}

// ConvoLine is one line of a call. Times are UTC.
type ConvoLine struct {
	At         string `json:"at"`
	Calls      int    `json:"calls"`
	Call       int64  `json:"call"`
	Line       int    `json:"line"`
	Speaker    string `json:"speaker"` // agent or caller
	Result     string `json:"result"`  // good, slow, no final, failed
	Problem    string `json:"problem,omitempty"`
	WaitMs     *int64 `json:"waitMs"`     // the other side stopping -> this line starting
	SttMs      *int64 `json:"sttMs"`      // asking for this line's words -> getting them
	LlmFirstMs *int64 `json:"llmFirstMs"` // asking the LLM -> its first word
	LlmMs      *int64 `json:"llmMs"`      // asking the LLM -> its whole line
	TtsMs      *int64 `json:"ttsMs"`      // asking the voice -> the line's audio
	WordErrs   int    `json:"wordErrors"`
	Words      int    `json:"words"`
	Said       string `json:"said"`
	Heard      string `json:"heard"`
}

// ConvoCall is a whole call, to read.
type ConvoCall struct {
	Call    int64       `json:"call"`
	Calls   int         `json:"calls"`
	Started string      `json:"started"`
	Ending  string      `json:"ending"`
	Lines   []ConvoLine `json:"lines"`
}

func convoStep(r *rung[*convoStats]) ConvoStepSnapshot {
	s := r.stats
	out := ConvoStepSnapshot{Calls: r.users, Status: r.status, Reasons: append([]string{}, r.reasons...), OpenAvg: r.openAvg(),
		CallsStarted: s.calls, CallsFailed: s.callsFailed, CallsEnded: s.callsEnded, Goodbyes: s.goodbyes, Turns: s.turns,
		Good: s.good, Slow: s.slow, NoFinal: s.noFinal, Failed: s.failed, WaitMs: withP95(s.waitMs), SttMs: withP95(s.sttMs),
		LlmFirstMs: withP95(s.llmFirstMs), LlmMs: withP95(s.llmMs), TtsMs: withP95(s.ttsMs), MeasuredS: *round1(r.measuredS()),
		Errors: topErrors(r.errors, 8)}
	if s.words > 0 {
		out.WordErrPct = round1(pctOf(s.wordErrs, s.words))
	}
	return out
}

func convoVerdict(o ConvoOptions) func(r *rung[*convoStats]) (bool, []string) {
	return func(r *rung[*convoStats]) (bool, []string) {
		s := r.stats
		var why []string
		if s.calls > 0 && pctOf(s.callsFailed, s.calls) > maxFailedPct {
			why = append(why, fmt.Sprintf("%d of %d calls could not connect or were cut off (more than %g%%)", s.callsFailed, s.calls, maxFailedPct))
		}
		if s.turns == 0 {
			return false, append(why, "No lines were measured")
		}
		if lost := s.failed + s.noFinal; pctOf(lost, s.turns) > maxFailedPct {
			why = append(why, fmt.Sprintf("%d of %d lines failed or got no final words (more than %g%%)", lost, s.turns, maxFailedPct))
		}
		if good := pctOf(s.good, s.turns); good < o.GoodPct {
			why = append(why, fmt.Sprintf("Only %.1f%% of lines started within %g ms of the other side stopping (needed %g%%)", good, o.MaxWaitMs, o.GoodPct))
		}
		if s.words > 0 {
			if wer := pctOf(s.wordErrs, s.words); wer > o.MaxWerPct {
				why = append(why, fmt.Sprintf("%.1f%% of the words were heard wrong (limit %g%%)", wer, o.MaxWerPct))
			}
		}
		return len(why) == 0, why
	}
}

// ------------------------------------------------------------------- the open line

// heardLine is one spoken line as the speech-to-text heard it.
type heardLine struct {
	started, stopped, asked, finalAt time.Time
	pieces                           []string
	partial, text                    string
	missed                           bool // no final in time: text is the partial words, as the live app uses
}

// openLine streams a call's audio to the speech-to-text in real time, 50 ms at a time: the faint hiss of
// an open line, and each line handed to play. It hands back what was heard.
type openLine struct {
	conn    *sttConn
	chunk   int
	noise   []byte
	commit  time.Duration
	onError func(string)
	play    chan []byte
	heard   chan heardLine
	dead    chan struct{}
	why     string // why it stopped; read after dead is closed
}

func newOpenLine(conn *sttConn, rate int, noise []byte, commit time.Duration, onError func(string)) *openLine {
	return &openLine{conn: conn, chunk: 2 * rate * int(sttChunk/time.Millisecond) / 1000, noise: noise, commit: commit,
		onError: onError, play: make(chan []byte), heard: make(chan heardLine, 1), dead: make(chan struct{})}
}

// say plays a line and waits for its words.
func (l *openLine) say(ctx context.Context, audio []byte) (heardLine, string) {
	select {
	case l.play <- audio:
	case <-l.dead:
		return heardLine{}, firstNonEmpty(l.why, "The connection was lost")
	case <-ctx.Done():
		return heardLine{}, ""
	}
	limit := time.NewTimer(time.Duration(len(audio)/l.chunk)*sttChunk + l.commit + sttGiveUpAfter + 5*time.Second)
	defer limit.Stop()
	select {
	case h := <-l.heard:
		return h, ""
	case <-l.dead:
		return heardLine{}, firstNonEmpty(l.why, "The connection was lost")
	case <-ctx.Done():
		return heardLine{}, ""
	case <-limit.C:
		return heardLine{}, "The speech-to-text stopped answering"
	}
}

func (l *openLine) run(ctx context.Context) {
	defer close(l.dead)
	noisePos := rand.IntN(len(l.noise)/l.chunk) * l.chunk
	var audio []byte
	var pos, late int // late: finals still to come for lines given up on
	var cur *heardLine
	var askAt time.Time
	deliver := func() {
		l.heard <- *cur
		cur = nil
	}
	stop := func(why string) {
		if ctx.Err() == nil {
			l.why = why
		}
	}
	tick := time.NewTimer(0)
	defer tick.Stop()
	next := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case a := <-l.play:
			cur, audio, pos = &heardLine{}, a, 0
			continue
		case ev, ok := <-l.conn.events:
			if !ok || ev.kind == "closed" {
				stop(firstNonEmpty(ev.text, "The connection was lost"))
				return
			}
			switch ev.kind {
			case "error":
				l.onError(ev.text)
			case "partial":
				if cur != nil {
					cur.partial = ev.text
				}
			case "final":
				if cur == nil || (late > 0 && cur.asked.IsZero()) { // the words of a line already given up on
					if ev.done && late > 0 {
						late--
					}
					continue
				}
				if ev.text != "" {
					cur.pieces = append(cur.pieces, ev.text)
				}
				if ev.done && !cur.asked.IsZero() {
					cur.finalAt, cur.text = ev.at, joinWords(cur.pieces)
					deliver()
				}
			case "empty":
				if cur != nil && !cur.asked.IsZero() && len(cur.pieces) > 0 {
					cur.finalAt, cur.text = ev.at, joinWords(cur.pieces)
					deliver()
				}
			}
			continue
		case <-tick.C:
		}

		if cur != nil && !cur.asked.IsZero() && time.Since(cur.asked) >= sttMissingAfter {
			cur.missed, cur.text = true, joinWords(append(cur.pieces, cur.partial))
			l.conn.forget.Store(true)
			late++
			deliver()
		}
		piece := make([]byte, l.chunk)
		filled := 0
		if audio != nil {
			filled = copy(piece, audio[pos:])
			pos += filled
		}
		for filled < l.chunk {
			n := copy(piece[filled:], l.noise[noisePos:])
			filled += n
			noisePos = (noisePos + n) % len(l.noise)
		}
		if err := l.conn.send(ctx, piece); err != nil {
			stop("Sending audio failed: " + plainNetError(err))
			return
		}
		sentAt := time.Now()
		if audio != nil && cur != nil {
			if cur.started.IsZero() {
				cur.started = sentAt
			}
			if pos >= len(audio) {
				cur.stopped, askAt, audio = sentAt, sentAt.Add(l.commit), nil
			}
		}
		if cur != nil && !cur.stopped.IsZero() && cur.asked.IsZero() && !sentAt.Before(askAt.Add(-sttChunk/2)) {
			if err := l.conn.endTurn(ctx); err != nil {
				stop("Asking for the words failed: " + plainNetError(err))
				return
			}
			cur.asked = time.Now()
		}
		next = next.Add(sttChunk)
		if time.Since(next) > time.Second {
			next = time.Now() // this PC fell far behind; don't send a burst of old audio
		}
		tick.Reset(time.Until(next))
	}
}

// ------------------------------------------------------------------- what an LLM says

var (
	endTag    = regexp.MustCompile(`(?i)\[\s*end\s*\]`)
	thinking  = regexp.MustCompile(`(?is)<think>.*?(</think>|$)`)
	starred   = regexp.MustCompile(`\*[^*]{1,80}\*`)
	nameFirst = regexp.MustCompile(`(?i)^\s*\**\s*(agent|caller|assistant|user|bot|customer)\s*\**\s*:\s*`)
	spaces    = regexp.MustCompile(`\s+`)
)

// cleanLine is what the voice says of an LLM's answer, and whether it ended the call.
func cleanLine(text string) (string, bool) {
	ended := endTag.MatchString(text)
	text = endTag.ReplaceAllString(text, " ")
	text = thinking.ReplaceAllString(text, " ")
	text = starred.ReplaceAllString(text, " ")
	text = strings.TrimSpace(spaces.ReplaceAllString(text, " "))
	text = strings.Trim(nameFirst.ReplaceAllString(text, ""), `"“” `)
	return short(text, convoLineMax), ended
}

// ------------------------------------------------------------------- the simulation

type ConvoSim struct {
	agent, caller ConvoSide
	ttsProvider   string
	agentTTS      ProviderConfig
	callerTTS     ProviderConfig
	stt           *sttPhase // only its address, key, model and rate are used
	opts          ConvoOptions
	l             *ladder[*convoStats]
	noise         []byte
	ctx           context.Context
	cancel        context.CancelFunc
	outputs       string
	nextID        atomic.Int64

	startedAt  time.Time
	mu         sync.Mutex
	running    bool
	finishedAt time.Time
	report     string
	summary    []string
	problems   []ConvoLine
	calls      []ConvoCall
}

type ConvoSideInfo struct {
	Name   string `json:"name"`
	Model  string `json:"model"`
	Host   string `json:"host"`
	Voice  string `json:"voice"`
	Script string `json:"script"`
}

type ConvoSnapshot struct {
	Running    bool                `json:"running"`
	Stopping   bool                `json:"stopping"`
	StartedAt  string              `json:"startedAt,omitempty"`
	FinishedAt *string             `json:"finishedAt"`
	Report     *string             `json:"report"`
	TimeLeft   *TimeLeft           `json:"timeLeft,omitempty"`
	Options    *ConvoOptions       `json:"options"`
	Agent      ConvoSideInfo       `json:"agent"`
	Caller     ConvoSideInfo       `json:"caller"`
	VoiceName  string              `json:"voiceName"`
	Stt        map[string]any      `json:"stt"`
	Status     string              `json:"status"`
	OpenNow    int64               `json:"openNow"`
	Passed     int                 `json:"passed"`
	FailedAt   int                 `json:"failedAt"`
	Steps      []ConvoStepSnapshot `json:"steps"`
	Summary    []string            `json:"summary"`
	CallsKept  int                 `json:"callsKept"`
}

func (c *ConvoSim) Running() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.running }

func (c *ConvoSim) Run() {
	defer c.cancel()
	c.l.run(c.ctx, c.slot)
	c.mu.Lock()
	c.finishedAt = time.Now()
	c.mu.Unlock()
	summary := convoSummary(c.Snapshot(), c.opts, ladderErrors(c.l))
	c.mu.Lock()
	c.summary = summary
	c.mu.Unlock()
	report := c.saveReport()
	c.mu.Lock()
	c.report, c.running = report, false
	c.mu.Unlock()
}

func (c *ConvoSim) slot(ctx context.Context) {
	for ctx.Err() == nil {
		if wait := c.call(ctx); wait > 0 {
			sleepCtx(ctx, wait)
		}
	}
}

// call runs one call and says how long to wait before the next.
func (c *ConvoSim) call(ctx context.Context) time.Duration {
	id := c.nextID.Add(1)
	r := c.l.begin()
	header := http.Header{}
	for k, v := range c.stt.header {
		header.Set(k, v)
	}
	conn, err := dialSTT(ctx, c.stt.target, header, c.stt.t.Insecure, false)
	if err == nil {
		if err = conn.start(ctx, c.stt.t.Model, c.stt.rate, "en"); err != nil {
			conn.close()
			err = &sttDialError{msg: "Could not start the session: " + plainNetError(err)}
		}
	}
	if ctx.Err() != nil {
		c.l.finish(r, nil)
		if err == nil {
			conn.close()
		}
		return 0
	}
	c.l.finish(r, func(r *rung[*convoStats]) {
		r.stats.calls++
		if err != nil {
			r.stats.callsFailed++
			r.addError("Speech-to-text: " + err.Error())
		}
	})
	if err != nil {
		var de *sttDialError
		if errors.As(err, &de) && de.retryAfter > 0 {
			return min(de.retryAfter, 30*time.Second)
		}
		return 2 * callRetryWait
	}

	c.l.open.Add(1)
	defer c.l.open.Add(-1)
	cctx, cancel := context.WithCancel(ctx)
	line := newOpenLine(conn, c.stt.rate, c.noise, seconds(c.opts.CommitMs/1000), c.l.noteError)
	go line.run(cctx)
	defer func() {
		cancel()
		<-line.dead
		conn.close()
	}()

	record := ConvoCall{Call: id, Started: time.Now().UTC().Format("2006-01-02T15:04:05Z")}
	ending := c.talk(cctx, line, id, &record)
	if len(record.Lines) == 0 || record.Calls == 0 {
		return 0
	}
	if ctx.Err() != nil {
		ending = "still going when the test ended"
	}
	record.Ending = ending
	c.mu.Lock()
	if len(c.calls) < maxConvoCalls {
		c.calls = append(c.calls, record)
	}
	c.mu.Unlock()
	if strings.HasPrefix(ending, "failed") {
		return callRetryWait
	}
	return 0
}

// talk is the call's conversation. It returns how the call ended.
func (c *ConvoSim) talk(ctx context.Context, line *openLine, id int64, record *ConvoCall) string {
	histories := [2][]chatMsg{
		{{Role: "system", Content: strings.TrimSpace(c.agent.Script) + "\n\n" + convoRules}, {Role: "user", Content: convoHello}},
		{{Role: "system", Content: strings.TrimSpace(c.caller.Script) + "\n\n" + convoRules}},
	}
	sides := [2]*ConvoSide{&c.agent, &c.caller}
	names := [2]string{"agent", "caller"}
	voices := [2]ProviderConfig{c.agentTTS, c.callerTTS}
	var prevStop time.Time
	for n := 1; n <= c.opts.MaxLines; n++ {
		me, other := (n-1)%2, n%2
		step := c.l.begin()
		ln := ConvoLine{Call: id, Line: n, Speaker: names[me], At: time.Now().UTC().Format("2006-01-02T15:04:05.000Z")}
		problem := ""
		var h heardLine
		reply, err := askLLM(ctx, sides[me].LLM, histories[me], c.opts.MaxTokens, 0.7)
		text, ended := cleanLine(reply.text)
		ln.Said = text
		switch {
		case ctx.Err() != nil:
			c.l.finish(step, nil)
			return "stopped"
		case err != nil:
			problem = fmt.Sprintf("LLM (%s): %v", names[me], err)
		case text == "" && ended: // said only goodbye's tag: hang up
			c.l.finish(step, nil)
			return "goodbye"
		case text == "":
			problem = fmt.Sprintf("LLM (%s): the answer was empty", names[me])
		}
		if problem == "" {
			first, total := reply.firstMs, reply.totalMs
			ln.LlmFirstMs, ln.LlmMs = &first, &total
			began := time.Now()
			audio, err := c.speak(ctx, voices[me], text)
			if ctx.Err() != nil {
				c.l.finish(step, nil)
				return "stopped"
			}
			if err != nil {
				problem = "Voice: " + err.Error()
			} else {
				tts := toMs(time.Since(began))
				ln.TtsMs = &tts
				var why string
				h, why = line.say(ctx, audio)
				if ctx.Err() != nil {
					c.l.finish(step, nil)
					return "stopped"
				}
				if why != "" {
					problem = "Speech-to-text: " + why
				}
			}
		}

		last := problem != "" || ended || n == c.opts.MaxLines
		if problem == "" {
			ln.Heard = h.text
			if !prevStop.IsZero() {
				w := toMs(h.started.Sub(prevStop))
				ln.WaitMs = &w
			}
			if !h.missed && !h.finalAt.IsZero() {
				s := toMs(max(h.finalAt.Sub(h.asked), 0))
				ln.SttMs = &s
			}
			ln.WordErrs, ln.Words = wordErrors(text, h.text)
		}
		switch {
		case problem != "":
			ln.Result, ln.Problem = "failed", problem
		case h.missed:
			ln.Result = "no final"
		case ln.WaitMs != nil && float64(*ln.WaitMs) > c.opts.MaxWaitMs:
			ln.Result = "slow"
		default:
			ln.Result = "good"
		}
		c.l.finish(step, func(r *rung[*convoStats]) {
			s := r.stats
			ln.Calls = r.users
			if record.Calls == 0 {
				record.Calls = r.users
			}
			s.turns++
			switch ln.Result {
			case "good":
				s.good++
			case "slow":
				s.slow++
			case "no final":
				s.noFinal++
			case "failed":
				s.failed++
				s.callsFailed++
				r.addError(problem)
			}
			for _, v := range []struct {
				p   *int64
				arr *[]int64
			}{{ln.WaitMs, &s.waitMs}, {ln.SttMs, &s.sttMs}, {ln.LlmFirstMs, &s.llmFirstMs}, {ln.LlmMs, &s.llmMs}, {ln.TtsMs, &s.ttsMs}} {
				if v.p != nil {
					*v.arr = append(*v.arr, *v.p)
				}
			}
			if ln.Result != "failed" {
				s.wordErrs += ln.WordErrs
				s.words += ln.Words
			}
			if last && problem == "" {
				s.callsEnded++
				if ended {
					s.goodbyes++
				}
			}
		})
		record.Lines = append(record.Lines, ln)
		if step != nil && (ln.Result != "good" || ln.WordErrs > 0) {
			c.mu.Lock()
			if len(c.problems) < maxProblemTurns {
				c.problems = append(c.problems, ln)
			}
			c.mu.Unlock()
		}
		if problem != "" {
			return "failed: " + problem
		}
		heard := h.text
		if heard == "" {
			heard = "..."
		}
		histories[me] = append(histories[me], chatMsg{Role: "assistant", Content: text})
		histories[other] = append(histories[other], chatMsg{Role: "user", Content: heard})
		prevStop = h.stopped
		if ended {
			return "goodbye"
		}
	}
	return "line limit"
}

// speak has the voice say a line, as the caller hears it over the phone, at the STT's rate.
func (c *ConvoSim) speak(ctx context.Context, cfg ProviderConfig, text string) ([]byte, error) {
	res, err := synthesize(ctx, c.ttsProvider, cfg, text)
	if err != nil {
		return nil, err
	}
	if res.Ext != "wav" {
		return nil, fmt.Errorf("the voice sent %s audio, but this needs WAV", firstNonEmpty(res.Ext, "unknown"))
	}
	pcm, rate, err := readWAV(res.Audio)
	if err != nil {
		return nil, err
	}
	speech := trimQuiet(phoneLine(pcm, rate), phoneRate)
	if len(speech) < phoneRate/10 {
		return nil, errors.New("the voice sent almost no speech")
	}
	return pcmBytes(resample(speech, phoneRate, c.stt.rate)), nil
}

func (c *ConvoSim) side(s ConvoSide) ConvoSideInfo {
	return ConvoSideInfo{Name: s.LLM.Name, Model: s.LLM.Model, Host: s.LLM.host(), Voice: s.Voice, Script: s.Script}
}

func (c *ConvoSim) Snapshot() ConvoSnapshot {
	const layout = "2006-01-02T15:04:05"
	c.mu.Lock()
	out := ConvoSnapshot{Running: c.running, StartedAt: c.startedAt.Format(layout), Options: &c.opts, Agent: c.side(c.agent),
		Caller: c.side(c.caller), VoiceName: providerNames[c.ttsProvider], Summary: slices.Clone(c.summary), CallsKept: len(c.calls),
		Stt: map[string]any{"host": c.stt.host(), "model": c.stt.t.Model, "rate": c.stt.rate}}
	if out.Summary == nil {
		out.Summary = []string{}
	}
	if !c.finishedAt.IsZero() {
		f := c.finishedAt.Format(layout)
		out.FinishedAt = &f
	}
	if c.report != "" {
		r := c.report
		out.Report = &r
	}
	going := c.running && c.finishedAt.IsZero() && c.ctx.Err() == nil
	c.mu.Unlock()
	out.Stopping = out.Running && c.ctx.Err() != nil
	if going {
		out.TimeLeft = c.l.timeLeft(time.Now())
	}
	out.OpenNow = c.l.open.Load()
	c.l.mu.Lock()
	out.Status = c.l.status
	out.Passed, out.FailedAt = c.l.result()
	for _, r := range c.l.rungs {
		out.Steps = append(out.Steps, convoStep(r))
	}
	c.l.mu.Unlock()
	return out
}

func (c *ConvoSim) lists() ([]ConvoLine, []ConvoCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]ConvoLine{}, c.problems...), append([]ConvoCall{}, c.calls...)
}

func (c *ConvoSim) saveReport() string {
	snap := c.Snapshot()
	snap.Running = false
	problems, calls := c.lists()
	data, _ := json.MarshalIndent(struct {
		ConvoSnapshot
		Lines []ConvoLine `json:"linesToCheck"`
		Calls []ConvoCall `json:"calls"`
	}{snap, problems, calls}, "", "  ")
	dir := filepath.Join(c.outputs, "loadtests")
	name := c.startedAt.Format("2006-01-02_150405") + "_llmcall.json"
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, name), data, 0o644)
	}
	if err != nil {
		log.Printf("could not save LLM call simulation report: %v", err)
		return ""
	}
	return "loadtests/" + name
}

// ------------------------------------------------------------------- summary

func convoSummary(snap ConvoSnapshot, o ConvoOptions, errs map[string]int) []string {
	var measured []ConvoStepSnapshot
	for _, s := range snap.Steps {
		if s.Turns > 0 {
			measured = append(measured, s)
		}
	}
	advice := convoAdvice(errs)
	if len(measured) == 0 {
		return append([]string{"No lines were measured."}, advice...)
	}
	at := func(calls int) *ConvoStepSnapshot {
		i := slices.IndexFunc(measured, func(s ConvoStepSnapshot) bool { return s.Calls == calls })
		if i < 0 {
			return nil
		}
		return &measured[i]
	}
	var out []string
	switch {
	case snap.Passed > 0 && snap.FailedAt > 0:
		out = append(out, fmt.Sprintf("The LLMs, voice and speech-to-text kept up together with %d calls at once, but not with %d.", snap.Passed, snap.FailedAt))
	case snap.Passed > 0:
		out = append(out, fmt.Sprintf("The LLMs, voice and speech-to-text kept up together at every step, up to %d calls at once. Their limit together is higher than this test went.", snap.Passed))
	case snap.FailedAt > 0:
		out = append(out, fmt.Sprintf("The LLMs, voice and speech-to-text didn't keep up together even at %d calls, the lowest step.", snap.FailedAt))
	}
	ref := at(snap.Passed)
	if ref == nil {
		ref = &measured[0]
	}
	if w := ref.WaitMs; w["p50"] > 0 {
		out = append(out, fmt.Sprintf("At %d calls, each side waited %d ms for the other to start answering, and 95 in 100 within %d ms (your limit is %g ms). Of that, %g ms is the wait before asking for the words, about %d ms the speech-to-text, about %d ms the LLM writing its whole line (its first word came after %d ms) and about %d ms the voice making it.",
			ref.Calls, w["p50"], w["p95"], o.MaxWaitMs, o.CommitMs, ref.SttMs["p50"], ref.LlmMs["p50"], ref.LlmFirstMs["p50"], ref.TtsMs["p50"]))
		out = append(out, "The live app starts speaking after the LLM's first sentence, and streams the voice, so a real caller waits a little less than this.")
	}
	if fail := at(snap.FailedAt); fail != nil {
		if len(fail.Reasons) > 0 {
			out = append(out, fmt.Sprintf("At %d calls: %s.", fail.Calls, lowerFirst(fail.Reasons[0])))
		}
		if first := measured[0]; first.Calls != fail.Calls {
			parts := []struct {
				name     string
				from, to int64
			}{
				{"the speech-to-text", first.SttMs["p95"], fail.SttMs["p95"]},
				{"the LLM", first.LlmMs["p95"], fail.LlmMs["p95"]},
				{"the voice", first.TtsMs["p95"], fail.TtsMs["p95"]},
			}
			slices.SortStableFunc(parts, func(a, b struct {
				name     string
				from, to int64
			}) int {
				return int((b.to - b.from) - (a.to - a.from))
			})
			if top := parts[0]; top.to > top.from {
				out = append(out, fmt.Sprintf("From %d to %d calls, the part that slowed down most was %s: 95 in 100 took up to %d ms, up from %d ms (%s went from %d to %d ms, %s from %d to %d ms).",
					first.Calls, fail.Calls, top.name, top.to, top.from, parts[1].name, parts[1].from, parts[1].to, parts[2].name, parts[2].from, parts[2].to))
			}
		}
	}
	if ref.WordErrPct != nil {
		out = append(out, fmt.Sprintf("The speech-to-text got %s%% of the words right at %d calls.", trimZero(100-*ref.WordErrPct), ref.Calls))
	}
	var ended, goodbyes int
	for _, s := range measured {
		ended += s.CallsEnded
		goodbyes += s.Goodbyes
	}
	switch {
	case ended > 0 && goodbyes == 0:
		out = append(out, fmt.Sprintf("No call ended with a goodbye: every one reached the %d-line limit. Tell the scripts when to end the call.", o.MaxLines))
	case ended > 0 && goodbyes == ended:
		out = append(out, fmt.Sprintf("All %d finished calls ended with a goodbye before the %d-line limit.", ended, o.MaxLines))
	case ended > 0:
		out = append(out, fmt.Sprintf("%d of %d finished calls ended with a goodbye; the rest reached the %d-line limit.", goodbyes, ended, o.MaxLines))
	}
	out = append(out, advice...)
	if snap.FailedAt > 0 {
		out = append(out, "Next: read a few calls below to check the conversation made sense, then run the LLM load test, the Call simulation and the STT simulation at the failing step to see which one gives way first on its own.")
	} else {
		out = append(out, "Next: read a few calls below to check the conversation made sense, then add bigger steps to find where they stop keeping up together.")
	}
	return out
}

// convoAdvice says what to check, from errors that each name their part: "LLM (agent): ...",
// "Speech-to-text: ..." or "Voice: ...".
func convoAdvice(errs map[string]int) []string {
	parts := map[string]map[string]int{"llm": {}, "stt": {}, "voice": {}}
	for msg, n := range errs {
		switch {
		case strings.HasPrefix(msg, "LLM"):
			parts["llm"][msg] = n
		case strings.HasPrefix(msg, "Speech-to-text"):
			parts["stt"][msg] = n
		case strings.HasPrefix(msg, "Voice"):
			parts["voice"][msg] = n
		}
	}
	out := llmErrorAdvice(parts["llm"])
	for _, line := range sttErrorAdvice(parts["stt"]) {
		out = append(out, "Speech-to-text: "+lowerFirst(line))
	}
	if len(parts["voice"]) > 0 {
		out = append(out, "Some lines failed in the voice. Check its address and key on Providers → Chatterbox, and the errors below.")
	}
	return out
}

// ------------------------------------------------------------------- HTTP

type convoRequest struct {
	Options ConvoOptions `json:"options"`
	Agent   ConvoSide    `json:"agent"`
	Caller  ConvoSide    `json:"caller"`
	Voice   struct {
		Provider string         `json:"provider"`
		Config   ProviderConfig `json:"config"`
	} `json:"voice"`
	Stt   SttTarget `json:"stt"`
	Steps []int     `json:"steps"`
}

func (req *convoRequest) build(outputs string) (*ConvoSim, error) {
	o := req.Options
	if err := o.validate(); err != nil {
		return nil, err
	}
	steps, err := stepList(req.Steps, 500, "calls")
	if err != nil {
		return nil, err
	}
	c := &ConvoSim{opts: o, ttsProvider: req.Voice.Provider, outputs: outputs}
	for i, side := range []*ConvoSide{&req.Agent, &req.Caller} {
		who := [2]string{"The agent", "The caller"}[i]
		if side.LLM, err = side.LLM.resolve(); err != nil {
			return nil, err
		}
		if side.LLM.Model == "" {
			return nil, fmt.Errorf("%s: enter its model name on the Providers page", side.LLM.Name)
		}
		if strings.TrimSpace(side.Script) == "" {
			return nil, fmt.Errorf("%s needs a script", who)
		}
		if len(side.Script) > 20000 {
			return nil, fmt.Errorf("%s's script is too long (20,000 characters at most)", who)
		}
	}
	c.agent, c.caller = req.Agent, req.Caller
	if _, ok := providerNames[req.Voice.Provider]; !ok {
		return nil, errors.New("Pick the voice: Chatterbox or Deepgram")
	}
	if c.agentTTS, err = clipVoiceConfig(req.Voice.Provider, req.Voice.Config, req.Agent.Voice); err != nil {
		return nil, err
	}
	if c.callerTTS, err = clipVoiceConfig(req.Voice.Provider, req.Voice.Config, req.Caller.Voice); err != nil {
		return nil, err
	}
	st := req.Stt
	st.Provider, st.Steps = "own", []int{1}
	if c.stt, err = newSttPhase(st, SttOptions{}); err != nil {
		return nil, err
	}
	c.noise = pcmBytes(lineNoise(3 * c.stt.rate))
	c.ctx, c.cancel = context.WithCancel(context.Background())
	c.startedAt, c.running = time.Now(), true
	c.l = newLadder("LLM call simulation", steps, o.RampS, o.HoldS, convoFinishS, o.StopOnFail, func() *convoStats { return &convoStats{} })
	c.l.verdict = convoVerdict(o)
	return c, nil
}

func (a *App) currentConvo() *ConvoSim { a.loadMu.Lock(); defer a.loadMu.Unlock(); return a.convo }

func (a *App) handleConvoStatus(w http.ResponseWriter, r *http.Request) {
	if c := a.currentConvo(); c != nil {
		writeJSON(w, 200, c.Snapshot())
		return
	}
	writeJSON(w, 200, ConvoSnapshot{Steps: []ConvoStepSnapshot{}, Summary: []string{}})
}

func (a *App) handleConvoStop(w http.ResponseWriter, r *http.Request) {
	if c := a.currentConvo(); c != nil {
		c.cancel()
	}
	a.handleConvoStatus(w, r)
}

func (a *App) handleConvoLines(w http.ResponseWriter, r *http.Request) {
	lines, calls := []ConvoLine{}, []ConvoCall{}
	if c := a.currentConvo(); c != nil {
		lines, calls = c.lists()
	}
	writeJSON(w, 200, map[string]any{"lines": lines, "calls": calls})
}

func (a *App) handleConvoStart(w http.ResponseWriter, r *http.Request) {
	var req convoRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "Request body must be JSON"})
		return
	}
	c, err := req.build(a.outputs)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	a.loadMu.Lock()
	defer a.loadMu.Unlock()
	if msg := a.busyLocked(); msg != "" {
		c.cancel()
		writeJSON(w, 409, map[string]any{"error": msg})
		return
	}
	a.convo = c
	go c.Run()
	writeJSON(w, 200, c.Snapshot())
}
