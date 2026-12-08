package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Match live app: each Chatterbox call loads the server the way the live voice app does.
//
//   - It opens its session while the phone rings. Some phones are never answered, but they still hold one.
//   - Audio is 16-bit, and each line is one "speak" message that carries its own flush.
//   - Its greeting, some replies and its fillers are made ahead over HTTP (/v1/audio/speech). If a greeting
//     or reply isn't ready in time, the session says it.
//   - A cancel that takes too long means a new connection (see simConn.interrupt).
//
// Two things differ on purpose, so the load stays at its highest. A call that the live app would move to
// Deepgram stays here and is counted. Lines that the live app could reuse from earlier calls are made
// again, unless Fillers is 0.

const (
	liveConnectLimit = 3 * time.Second // CONNECT_SECONDS
	liveAheadLimit   = time.Second     // AHEAD_SECONDS: how long a line made ahead may keep the caller waiting
	fillersAtOnce    = 3               // RENDER_AT_ONCE
)

var fillerLines = []string{"Okay.", "Sure, one moment.", "Let me check that.", "Alright.", "I see.", "Just a second."}

// setLive switches the phase to the live app's audio and requests. Call it before run.
func (p *SimPhase) setLive() error {
	for i, v := range p.voices {
		u, err := url.Parse(v.target)
		if err != nil {
			return err
		}
		q := u.Query()
		q.Set("encoding", "linear16")
		q.Set("sample_rate", strconv.Itoa(p.Opts.AudioRate))
		u.RawQuery = q.Encode()
		p.voices[i].target = u.String()
	}
	speech, err := p.restURL("/v1/audio/speech")
	if err != nil {
		return err
	}
	p.live, p.bytesPerSecond, p.speechURL = true, 2*p.Opts.AudioRate, speech
	return nil
}

// ------------------------------------------------------------------- ringing

type answered struct {
	conn *simConn
	wait time.Duration // without a connection: how long to wait before dialling again
}

func (p *SimPhase) ringTime() time.Duration { return seconds(p.Opts.RingS * between(0.5, 1.5)) }

// liveSlot is one phone line. Its next call rings while the current one is still talking, so the number
// of calls talking stays steady.
func (p *SimPhase) liveSlot(ctx context.Context) {
	call := <-p.ring(ctx, time.Now(), nil)
	for ctx.Err() == nil {
		if call.conn == nil {
			if !sleepCtx(ctx, call.wait) {
				return
			}
			call = <-p.ring(ctx, time.Now(), nil)
			continue
		}
		p.ringing.Add(-1)
		deadline, ended := time.Now().Add(p.callLength()), make(chan struct{})
		next := p.ring(ctx, deadline, ended)
		p.talk(ctx, call.conn, deadline)
		close(ended)
		call = <-next
	}
	if call.conn != nil {
		p.ringing.Add(-1)
		call.conn.drop()
	}
}

// ring dials a call that will be answered at about the given time, or as soon as it can be once hurry
// is closed. It also dials the calls nobody answers. It always sends one result.
func (p *SimPhase) ring(ctx context.Context, at time.Time, hurry <-chan struct{}) <-chan answered {
	out := make(chan answered, 1)
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		rings := p.ringTime()
		start := time.NewTimer(time.Until(at.Add(-rings)))
		defer start.Stop()
		select {
		case <-ctx.Done():
		case <-hurry:
		case <-start.C:
		}
		if ctx.Err() != nil {
			out <- answered{}
			return
		}
		extra := 100/p.Opts.AnsweredPct - 1
		for n := int(extra + rand.Float64()); n > 0; n-- {
			p.wg.Add(1)
			go func() { defer p.wg.Done(); p.unanswered(ctx) }()
		}
		conn, wait := p.connect(ctx, p.pickVoice())
		if conn != nil {
			p.ringing.Add(1)
			sleepCtx(ctx, rings)
		}
		out <- answered{conn, wait}
	}()
	return out
}

// unanswered is a call that rings and then ends. It takes voices in its own order, so answered calls
// still share theirs evenly.
func (p *SimPhase) unanswered(ctx context.Context) {
	if !sleepCtx(ctx, seconds(rand.Float64()*p.Opts.RingS)) {
		return
	}
	conn, _ := p.connect(ctx, p.voices[(p.nextUnanswered.Add(1)-1)%int64(len(p.voices))])
	if conn == nil {
		return
	}
	p.ringing.Add(1)
	defer p.ringing.Add(-1)
	if sleepCtx(ctx, p.ringTime()) {
		conn.hangUp()
	} else {
		conn.drop()
	}
}

// waitForAnswers lets a step's last calls finish ringing, so measuring starts with all of them talking.
func (p *SimPhase) waitForAnswers(ctx context.Context, calls int) {
	for end := time.Now().Add(seconds(1.5*p.Opts.RingS) + connectTimeout); time.Now().Before(end) && p.open.Load() < int64(calls); {
		if !sleepCtx(ctx, 50*time.Millisecond) {
			return
		}
	}
}

// ------------------------------------------------------------------- lines made ahead

// liveCall makes one call's HTTP requests. Like the live app, each call has its own HTTP/1.1 connections.
type liveCall struct {
	p         *SimPhase
	ctx       context.Context
	cancel    context.CancelFunc
	voice     string
	transport *http.Transport
	client    *http.Client
}

func (p *SimPhase) newLiveCall(ctx context.Context, voice string) *liveCall {
	c := &liveCall{p: p, voice: voice, transport: newTransport(p.Config.Insecure)}
	c.ctx, c.cancel = context.WithCancel(ctx)
	c.transport.ForceAttemptHTTP2 = false
	c.transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	// Never follow a redirect: it would take the key with it.
	c.client = &http.Client{Transport: c.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	var next atomic.Int64
	for range min(fillersAtOnce, p.Opts.Fillers) {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			for next.Add(1) <= int64(p.Opts.Fillers) && c.ctx.Err() == nil {
				c.fetch(newAheadLine(), p.fresh(fillerLines[rand.IntN(len(fillerLines))]))
			}
		}()
	}
	return c
}

func (c *liveCall) end() {
	c.cancel()
	c.transport.CloseIdleConnections()
}

// aheadLine is a line being made over HTTP. Read the first fields after started, and the rest after done.
type aheadLine struct {
	started chan struct{}
	first   time.Duration // request sent -> first audio
	done    chan struct{}
	audio   time.Duration
	err     string
}

func newAheadLine() *aheadLine {
	return &aheadLine{started: make(chan struct{}), done: make(chan struct{})}
}

// say makes a line over HTTP and plays it when it is due. The caller's hello covers the start of a
// greeting's wait, and a filler covers a reply's. It returns false if the session must say the line.
func (c *liveCall) say(ctx context.Context, text string, greeting bool) (time.Duration, bool) {
	line := newAheadLine()
	c.p.wg.Add(1)
	go func() { defer c.p.wg.Done(); c.fetch(line, text) }()
	covered := between(0.8, 1.5)
	if greeting {
		covered = between(1, 2)
	}
	if !sleepCtx(ctx, seconds(covered)) {
		return 0, false
	}
	step := c.p.begin()
	played, ok := c.play(ctx, line)
	if ctx.Err() != nil {
		c.p.finish(step, nil)
		return 0, false
	}
	c.p.finish(step, func(s *simStep) {
		if !ok {
			s.saidLive++
		}
	})
	return played, ok
}

func (c *liveCall) play(ctx context.Context, line *aheadLine) (time.Duration, bool) {
	limit := time.NewTimer(liveAheadLimit)
	defer limit.Stop()
	select {
	case <-ctx.Done():
		return 0, false
	case <-limit.C:
		return 0, false
	case <-line.done:
	case <-line.started:
	}
	begin := time.Now()
	select {
	case <-ctx.Done():
		return 0, false
	case <-line.done:
	}
	if line.err != "" { // the live app says a line that broke off again, whole
		return 0, false
	}
	return line.audio, sleepCtx(ctx, line.audio-time.Since(begin))
}

// fetch makes one line and records how that went.
func (c *liveCall) fetch(line *aheadLine, text string) {
	defer close(line.done)
	step := c.p.begin()
	line.err = c.request(line, text)
	if line.err != "" && c.ctx.Err() != nil { // the call ended first
		c.p.finish(step, nil)
		return
	}
	c.p.finish(step, func(s *simStep) {
		s.aheadLines++
		if line.first > 0 {
			s.aheadFirst = append(s.aheadFirst, line.first.Milliseconds())
		}
		if line.err != "" {
			msg := "Made ahead over HTTP: " + line.err
			s.aheadFailed++
			if s.aheadCauses == nil {
				s.aheadCauses = map[string]int{}
			}
			s.aheadCauses[failureCause(msg)]++
			s.addError(msg)
		}
	})
}

func (c *liveCall) request(line *aheadLine, text string) string {
	rate := c.p.Opts.AudioRate
	body, _ := json.Marshal(map[string]any{"input": text, "voice": c.voice, "response_format": "pcm", "sample_rate": rate, "stream": true})
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()

	// One timer holds whichever limit applies now. When it runs out, it stops the request.
	var problem atomic.Pointer[string]
	stage := func(s string) { problem.Store(&s) }
	var timedOut atomic.Bool
	stage(fmt.Sprintf("Could not connect within %gs", liveConnectLimit.Seconds()))
	timer := time.AfterFunc(liveConnectLimit, func() { timedOut.Store(true); cancel() })
	defer timer.Stop()

	begin := time.Now()
	var sent atomic.Pointer[time.Time]
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if now := time.Now(); info.Err == nil && sent.CompareAndSwap(nil, &now) {
			stage(fmt.Sprintf("No audio within %gs", liveWaitLimit.Seconds()))
			timer.Reset(liveWaitLimit)
		}
	}})
	failed := func(otherwise string) string {
		if timedOut.Load() {
			return *problem.Load()
		}
		return otherwise
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.p.speechURL, bytes.NewReader(body))
	if err != nil {
		return "Bad address"
	}
	req.Header = c.p.header.Clone()
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return failed("Could not connect")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return strings.TrimSpace(fmt.Sprintf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(preview(detail))))
	}
	// The live app plays only audio that says what it is. Anything else could be noise.
	encoding, gotRate := strings.ToLower(strings.TrimSpace(resp.Header.Get("X-Encoding"))), strings.TrimSpace(resp.Header.Get("X-Sample-Rate"))
	if encoding != "pcm" && encoding != "linear16" || gotRate != strconv.Itoa(rate) {
		return fmt.Sprintf("the live app wouldn't use this answer. X-Encoding is %q and X-Sample-Rate is %q, not pcm and %d", encoding, gotRate, rate)
	}

	total, firstAt := 0, time.Time{}
	buf := make([]byte, 16<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			now := time.Now()
			total += n
			if firstAt.IsZero() {
				firstAt = now
				from := begin
				if t := sent.Load(); t != nil {
					from = *t
				}
				line.first = max(now.Sub(from), 1)
				stage("Audio stopped part-way")
				close(line.started)
			}
			line.audio = time.Duration(total) * time.Second / time.Duration(c.p.bytesPerSecond)
			timer.Reset(max(liveWaitLimit, firstAt.Add(line.audio).Sub(now)))
		}
		switch {
		case err == nil:
		case err != io.EOF:
			return failed("Connection lost part-way")
		case total == 0:
			return "The line finished without any audio"
		case total%2 != 0:
			return "The line ended in the middle of a sample"
		default:
			return ""
		}
	}
}
