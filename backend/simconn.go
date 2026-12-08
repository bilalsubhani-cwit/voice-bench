package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// One streaming WebSocket per simulated call, 8 kHz mu-law, the way a phone system uses it.
//
//	sessions  Chatterbox /v1/sessions           speak+flush / cancel / close (Asterisk, custom call servers)
//	deepgram  /v1/speak, Deepgram's own protocol Speak+Flush / Clear / Close (LiveKit, Deepgram itself)

const (
	simBytesPerSecond = 8000                  // mu-law, 8 kHz, mono: one byte per sample
	playoutBuffer     = 60 * time.Millisecond // a phone leg buffers about three 20 ms packets before playing
	audibleGap        = 20 * time.Millisecond // a gap shorter than one packet is not heard
	connectTimeout    = 10 * time.Second      // open the socket and become ready
	replyTimeout      = 5 * time.Second       // "cleared" after a barge-in
)

// lineTimeout is how long a call waits for new data while a line is being generated.
// A variable so tests can shorten it.
var lineTimeout = 15 * time.Second

type simMsg struct {
	at    time.Time
	audio int            // bytes of audio, or
	event map[string]any // a JSON event
	err   error          // the connection ended
}

type simConn struct {
	ws          *websocket.Conn
	protocol    string
	msgs        chan simMsg
	quit        chan struct{}
	interrupted bool         // the previous line was cancelled: a late "flushed" may still arrive
	session     string       // the server's id for this call, to find it in the server's logs
	voice       string       // the voice this call asked for, kept for the whole call
	serverVoice string       // the voice the server says it is using, if it says
	pingUs      atomic.Int64 // latest WebSocket ping round trip in microseconds, 0 if unknown

	target         string // the URL it was opened with
	bytesPerSecond int    // of audio; 0 = simBytesPerSecond
	live           bool   // behave like the live app (see liveapp.go)

	onPing func(at time.Time, took time.Duration, lost bool) // told of every ping, if set
}

type dialError struct {
	msg        string
	retryAfter time.Duration
}

func (e *dialError) Error() string { return e.msg }

// streamURL turns the provider's HTTP URL into its WebSocket URL, e.g.
// https://host:8444/v1/audio/speech -> wss://host:8444/v1/sessions?encoding=mulaw&sample_rate=8000&voice=hannah
func streamURL(base, protocol, voice string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https", "wss":
		u.Scheme = "wss"
	case "http", "ws":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("URL '%s' must start with https:// or http://", base)
	}
	prefix := strings.TrimRight(u.Path, "/")
	if i := strings.Index(u.Path, "/v1"); i >= 0 {
		prefix = u.Path[:i]
	}
	q := url.Values{}
	q.Set("encoding", "mulaw")
	q.Set("sample_rate", "8000")
	if protocol == "deepgram" {
		u.Path = prefix + "/v1/speak"
		if voice != "" {
			q.Set("model", voice)
		}
	} else {
		u.Path = prefix + "/v1/sessions"
		if voice != "" {
			q.Set("voice", voice)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// streamTarget works out the WebSocket URL and headers for a provider from its normal settings.
func streamTarget(provider, protocol string, cfg ProviderConfig) (string, http.Header, error) {
	prefix := envPrefixes[provider]
	base := firstNonEmpty(cfg.URL, env(prefix+"_URL"))
	key := firstNonEmpty(cfg.APIKey, env(prefix+"_API_KEY"))
	headers := map[string]string{}
	var voice string
	if provider == "deepgram" {
		if key == "" {
			return "", nil, errors.New("Deepgram API key is missing")
		}
		base = firstNonEmpty(base, deepgramDefaultURL)
		voice = firstNonEmpty(cfg.Model, deepgramDefaultModel)
		addAuth(headers, "token", key)
	} else {
		if base == "" {
			return "", nil, fmt.Errorf("%s URL is missing. Add it on the Providers tab", providerNames[provider])
		}
		var body map[string]any
		if json.Unmarshal([]byte(cfg.BodyTemplate), &body) == nil {
			voice, _ = body["voice"].(string)
		}
		addAuth(headers, cfg.AuthType, key)
	}
	target, err := streamURL(base, protocol, voice)
	if err != nil {
		return "", nil, err
	}
	h := http.Header{}
	for k, v := range headers {
		h.Set(k, v)
	}
	return target, h, nil
}

// dialSim opens one call's connection and waits until the server is ready for text.
func dialSim(ctx context.Context, target string, header http.Header, protocol string, insecure bool) (*simConn, error) {
	client := clientVerified
	if insecure {
		client = clientInsecure
	}
	dctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	ws, resp, err := websocket.Dial(dctx, target, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil {
		de := &dialError{msg: "Could not open the call: " + err.Error()}
		if dctx.Err() != nil {
			de.msg = fmt.Sprintf("Could not open the call within %gs", connectTimeout.Seconds())
		}
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			detail := ""
			if resp.Body != nil {
				b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
				detail = strings.TrimSpace(preview(b))
			}
			de.msg = fmt.Sprintf("Opening the call: HTTP %d %s", resp.StatusCode, firstNonEmpty(detail, http.StatusText(resp.StatusCode)))
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
				de.retryAfter = time.Duration(s) * time.Second
			}
		}
		return nil, de
	}
	ws.SetReadLimit(4 << 20)
	c := &simConn{ws: ws, protocol: protocol, msgs: make(chan simMsg, 256), quit: make(chan struct{})}
	if resp != nil {
		c.session = resp.Header.Get("X-Request-Id")
	}
	go c.readLoop(ctx)
	if protocol == "deepgram" {
		return c, nil // Deepgram's protocol has no "ready" event
	}
	for {
		select {
		case <-dctx.Done():
			c.drop()
			return nil, &dialError{msg: fmt.Sprintf("Connected, but no 'ready' event within %gs", connectTimeout.Seconds())}
		case m := <-c.msgs:
			if m.err != nil {
				c.drop()
				return nil, &dialError{msg: "Closed before the call was ready: " + closeReason(m.err)}
			}
			switch eventType(m.event) {
			case "ready":
				c.serverVoice, _ = m.event["voice"].(string)
				for _, k := range []string{"session_id", "session", "id"} {
					if id, ok := m.event[k].(string); ok && id != "" {
						c.session = id
						break
					}
				}
				return c, nil
			case "error":
				c.drop()
				return nil, &dialError{msg: "Opening the call: " + eventText(m.event)}
			}
		}
	}
}

// readLoop timestamps everything the moment it arrives, independent of what the call is doing.
func (c *simConn) readLoop(ctx context.Context) {
	for {
		typ, data, err := c.ws.Read(ctx)
		m := simMsg{at: time.Now(), err: err}
		if err == nil {
			if typ == websocket.MessageBinary {
				m.audio = len(data)
			} else if json.Unmarshal(data, &m.event) != nil {
				continue
			}
		}
		select {
		case c.msgs <- m:
		case <-c.quit:
			return
		}
		if err != nil {
			return
		}
	}
}

func eventType(e map[string]any) string { s, _ := e["type"].(string); return strings.ToLower(s) }

func eventText(e map[string]any) string {
	if inner, ok := e["error"].(map[string]any); ok {
		e = inner
	}
	var parts []string
	for _, k := range []string{"code", "err_code", "warn_code", "message", "err_msg", "warn_msg", "description"} {
		if s, ok := e[k].(string); ok && s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		b, _ := json.Marshal(e)
		return preview(b)
	}
	return strings.Join(parts, ": ")
}

// These warnings mean part of the speech is missing. "flushed" still follows, so without this check a
// line could count as good when the caller didn't hear all of it.
var lossCodes = []string{"engine_error", "server_busy", "too_many_streams", "engine_starting", "queue_full",
	"text_too_long", "bad_json", "unknown_type"}

func losesSpeech(e map[string]any) bool {
	for _, k := range []string{"warn_code", "err_code", "code"} {
		if code, ok := e[k].(string); ok && slices.Contains(lossCodes, strings.ToLower(code)) {
			return true
		}
	}
	return false
}

func closeReason(err error) string {
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		return strings.TrimSpace(fmt.Sprintf("server closed the connection (%d) %s", int(ce.Code), ce.Reason))
	}
	return "connection lost"
}

func (c *simConn) send(ctx context.Context, v any) error {
	b, _ := json.Marshal(v)
	wctx, cancel := context.WithTimeout(ctx, replyTimeout)
	defer cancel()
	return c.ws.Write(wctx, websocket.MessageText, b)
}

// sendSpeak sends a whole reply, then immediately a separate flush: without one the server can't know
// the reply is finished and holds back its last (or only) sentence. The speak message must not also
// carry "flush": true. That would be a second flush, whose "flushed" reply would hit the next line.
func (c *simConn) sendSpeak(ctx context.Context, text string) error {
	if c.live { // one message, so still only one flush
		return c.send(ctx, map[string]any{"type": "speak", "text": text, "flush": true})
	}
	speak, flush := "speak", "flush"
	if c.protocol == "deepgram" {
		speak, flush = "Speak", "Flush"
	}
	if err := c.send(ctx, map[string]any{"type": speak, "text": text}); err != nil {
		return err
	}
	return c.send(ctx, map[string]any{"type": flush})
}

// ping measures the network round trip on this call's own connection. It never waits on speech,
// so it shows how much of a delay is the network rather than the TTS.
func (c *simConn) ping(ctx context.Context) {
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	begin := time.Now()
	err := c.ws.Ping(pctx)
	took := time.Since(begin)
	if err == nil {
		c.pingUs.Store(max(took.Microseconds(), 1))
	}
	// Without the unanswered pings, the worst network delays would be missing.
	lost := err != nil && errors.Is(pctx.Err(), context.DeadlineExceeded)
	select {
	case <-c.quit: // the call ended, which is why there was no answer
		return
	default:
	}
	if c.onPing != nil && ctx.Err() == nil && (err == nil || lost) {
		c.onPing(begin, took, lost)
	}
}

func (c *simConn) sendCancel(ctx context.Context) error {
	if c.protocol == "deepgram" {
		return c.send(ctx, map[string]any{"type": "Clear"})
	}
	return c.send(ctx, map[string]any{"type": "cancel"})
}

// hangUp ends the call politely and waits for the server to close, so its open-call count goes down
// before the next simulated call connects.
func (c *simConn) hangUp() {
	typ := "close"
	if c.protocol == "deepgram" {
		typ = "Close"
	}
	close(c.quit)
	_ = c.send(context.Background(), map[string]any{"type": typ})
	_ = c.ws.Close(websocket.StatusNormalClosure, "")
}

// drop cuts the connection without waiting.
func (c *simConn) drop() {
	close(c.quit)
	_ = c.ws.CloseNow()
}

type lineResult struct {
	cancelled    bool // the whole simulation was stopped; don't count this line
	err          string
	started      bool          // some audio arrived (first can round to 0 for a cached line)
	first        time.Duration // text sent -> first audio
	played       time.Duration // how long the agent was heard speaking
	gaps         int           // audible pauses because audio arrived too late
	gapsBetween  int           // of those, after the server had finished a part of the line (segment_done)
	gapTotal     time.Duration
	cached       bool
	serverFirst  int64 // the server's own ttfa_ms, -1 if not reported
	stopped      time.Duration
	stopMeasured bool // a barge-in was confirmed by the server
	slowStop     bool // the live app would have replaced the connection (see liveapp.go)
	hungUp       bool // the call reached its planned length
	warnings     []string
	incomplete   string // a warning that part of the line's speech is missing
	move         string // why the live app would have moved the call to Deepgram, if it would have

	interrupted bool // the caller talked over it
	replace     bool // the call needs a new connection, as in the live app

	// Timeline, for comparing with the server's logs.
	textAt, flushAt, audioAt, doneAt, endAt time.Time
	pingUs                                  int64
}

// speak sends one line and follows it until the caller has heard all of it, interrupts it
// (bargeAfter > 0, counted from first audio), or hangs up at the deadline.
//
// It plays the audio on a virtual phone: playback starts playoutBuffer after the first audio
// and consumes it in real time. When it runs out before more arrives, the caller hears a gap.
func (c *simConn) speak(ctx context.Context, text string, bargeAfter time.Duration, deadline time.Time) lineResult {
	var live liveWatch
	r := c.follow(ctx, text, bargeAfter, deadline, &live)
	r.endAt = time.Now()
	r.move = live.move(r)
	return r
}

func (c *simConn) follow(ctx context.Context, text string, bargeAfter time.Duration, deadline time.Time, live *liveWatch) lineResult {
	start := time.Now() // the connection is already open, so connecting is never part of a line's time
	r := lineResult{serverFirst: -1, textAt: start, pingUs: c.pingUs.Load()}
	if err := c.sendSpeak(ctx, text); err != nil {
		r.cancelled, r.err = ctx.Err() != nil, "Connection lost while sending text"
		return r
	}
	r.flushAt = time.Now()

	var playStart, playEnd time.Time // playEnd: when the audio received so far runs out
	var audio time.Duration
	flushed, pastDeadline, parts := false, false, 0
	gap := func(late time.Duration) {
		r.gaps++
		r.gapTotal += late
		if parts > 0 { // the server had finished a sentence, and the next one came late
			r.gapsBetween++
		}
	}
	// cutShort ends the line early at t. A stall still in progress counts: the caller is hearing it.
	cutShort := func(t time.Time) time.Duration {
		if !flushed {
			live.check(t)
		}
		if late := t.Sub(playEnd); !flushed && late > audibleGap {
			gap(late)
		}
		return min(max(t.Sub(playStart)-r.gapTotal, 0), audio)
	}

	quiet := time.NewTimer(lineTimeout)
	defer quiet.Stop()
	hang := time.NewTimer(time.Until(deadline))
	defer hang.Stop()
	var barge, finished <-chan time.Time // nil until armed

	for {
		select {
		case <-ctx.Done():
			r.cancelled = true
			return r

		case <-quiet.C:
			if flushed {
				continue
			}
			if playStart.IsZero() {
				r.err = fmt.Sprintf("No audio within %gs", lineTimeout.Seconds())
			} else {
				r.err = fmt.Sprintf("Audio stopped and the line never finished (%gs)", lineTimeout.Seconds())
			}
			return r

		case <-hang.C:
			if playStart.IsZero() {
				// Keep waiting for first audio: dropping slow lines here would hide the worst delays.
				pastDeadline = true
				continue
			}
			r.hungUp, r.played = true, cutShort(time.Now())
			return r

		case <-barge:
			r.interrupted, r.played = true, cutShort(time.Now())
			c.interrupt(ctx, &r, flushed)
			return r

		case <-finished:
			r.played = audio
			return r

		case m := <-c.msgs:
			if !quiet.Stop() {
				select {
				case <-quiet.C:
				default:
				}
			}
			quiet.Reset(lineTimeout)
			switch {
			case m.err != nil:
				r.cancelled, r.err = ctx.Err() != nil, "Call dropped: "+closeReason(m.err)
				return r

			case m.audio > 0:
				if playStart.IsZero() {
					r.started, r.first, r.audioAt = true, m.at.Sub(start), m.at
					if pastDeadline {
						r.hungUp = true
						return r
					}
					playStart = m.at.Add(playoutBuffer)
					playEnd = playStart
					if bargeAfter > 0 {
						t := time.NewTimer(bargeAfter)
						defer t.Stop()
						barge = t.C
					}
				} else if late := m.at.Sub(playEnd); late > audibleGap {
					gap(late)
					playEnd = m.at
				} else if late > 0 {
					playEnd = m.at
				}
				d := time.Duration(m.audio) * time.Second / time.Duration(cmp.Or(c.bytesPerSecond, simBytesPerSecond))
				live.add(m.at, d)
				audio += d
				playEnd = playEnd.Add(d)

			default:
				switch eventType(m.event) {
				case "segment_done":
					parts++
					if v, ok := m.event["cached"].(bool); ok && v {
						r.cached = true
					}
					if v, ok := m.event["ttfa_ms"].(float64); ok && r.serverFirst < 0 {
						r.serverFirst = int64(v)
					}
				case "warning":
					r.warnings = append(r.warnings, "Warning: "+eventText(m.event))
					if r.incomplete == "" && losesSpeech(m.event) {
						r.incomplete = "Speech incomplete: " + eventText(m.event)
					}
				case "error":
					r.err = eventText(m.event)
					return r
				case "flushed":
					if playStart.IsZero() {
						if c.interrupted {
							c.interrupted = false // belongs to the line the caller interrupted
							continue
						}
						r.err = "The line finished without any audio"
						return r
					}
					live.check(m.at)
					flushed, c.interrupted, r.doneAt = true, false, m.at
					t := time.NewTimer(time.Until(playEnd))
					defer t.Stop()
					finished = t.C
				}
			}
		}
	}
}

// interrupt is the caller talking over the agent: cancel, then time how long until the server confirms.
func (c *simConn) interrupt(ctx context.Context, r *lineResult, flushed bool) {
	owed := !flushed // the live app has nothing to cancel once all the audio has come
	limit := replyTimeout
	if c.live {
		if !owed {
			return
		}
		limit = liveCancelLimit
	}
	begin := time.Now()
	if err := c.sendCancel(ctx); err != nil {
		r.cancelled, r.err = ctx.Err() != nil, "Connection lost during barge-in"
		return
	}
	timeout := time.NewTimer(limit)
	defer timeout.Stop()
	for {
		select {
		case <-ctx.Done():
			r.cancelled = true
			return
		case <-timeout.C:
			r.slowStop = owed
			if c.live {
				r.replace = true
				return
			}
			if !flushed { // after "flushed" there was nothing left to stop, so silence is fine
				r.err = fmt.Sprintf("Barge-in not confirmed within %gs", replyTimeout.Seconds())
			}
			return
		case m := <-c.msgs:
			if m.err != nil {
				if c.live && ctx.Err() == nil {
					r.replace = true
					r.warnings = append(r.warnings, "Warning: the connection dropped during a barge-in and was replaced: "+closeReason(m.err))
					return
				}
				r.cancelled, r.err = ctx.Err() != nil, "Call dropped during barge-in: "+closeReason(m.err)
				return
			}
			switch eventType(m.event) {
			case "flushed":
				flushed = true
			case "cleared":
				r.stopped, r.stopMeasured = m.at.Sub(begin), true
				r.slowStop = owed && r.stopped > liveCancelLimit
				c.interrupted = !flushed
				return
			}
		}
	}
}

// listen is the caller's turn. It returns "" when the turn is over, "hangup", "stop" or an error text.
func (c *simConn) listen(ctx context.Context, d time.Duration, deadline time.Time) string {
	outcome := ""
	if left := time.Until(deadline); left < d {
		d, outcome = left, "hangup"
	}
	go c.ping(ctx) // nobody is speaking, so it can't disturb a line
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return "stop"
		case <-t.C:
			return outcome
		case m := <-c.msgs:
			if m.err != nil {
				if ctx.Err() != nil {
					return "stop"
				}
				return "Call dropped: " + closeReason(m.err)
			}
			if eventType(m.event) == "flushed" {
				c.interrupted = false
			}
		}
	}
}
