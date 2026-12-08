package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeTTS is a streaming TTS server whose behaviour each test controls.
type fakeTTS struct {
	firstDelay  time.Duration // text -> first audio
	chunks      []int         // bytes per audio frame
	chunkGap    time.Duration // pause between frames
	maxOpen     int64         // refuse more calls than this with 429
	noAudio     bool          // "flushed" without any audio
	dropAfter   int           // close the connection after this many lines
	silent      bool          // never answer
	cached      bool
	httpStatus  int           // refuse HTTP lines with this
	httpPlain   bool          // HTTP answers don't say what their audio is
	httpDelay   time.Duration // request -> first audio over HTTP
	warning     string        // sent before "flushed"
	cancelDelay time.Duration // cancel -> "cleared"
	partEvery   int           // send segment_done after every this many frames, as for each sentence

	open, peak atomic.Int64
	mu         sync.Mutex
	texts      []string
	received   []string // every message type, in order
	paths      []string
	bodies     []string // of HTTP lines
	auth       string
}

// speech is one line over HTTP.
func (f *fakeTTS) speech(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.bodies = append(f.bodies, string(body))
	f.mu.Unlock()
	if f.httpStatus != 0 {
		w.WriteHeader(f.httpStatus)
		fmt.Fprint(w, `{"error":{"code":"server_busy"}}`)
		return
	}
	if !f.httpPlain {
		w.Header().Set("X-Encoding", "pcm")
		w.Header().Set("X-Sample-Rate", "24000")
	}
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
	time.Sleep(f.firstDelay + f.httpDelay)
	for _, size := range f.chunks {
		_, _ = w.Write(make([]byte, size))
	}
}

func (f *fakeTTS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/v1/audio/speech") {
		f.speech(w, r)
		return
	}
	f.mu.Lock()
	f.paths = append(f.paths, r.URL.String())
	f.auth = r.Header.Get("Authorization")
	f.mu.Unlock()
	n := f.open.Add(1)
	defer f.open.Add(-1)
	if f.maxOpen > 0 && n > f.maxOpen {
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"code":"too_many_calls","message":"open-call limit reached"}}`)
		return
	}
	for p := f.peak.Load(); n > p && !f.peak.CompareAndSwap(p, n); p = f.peak.Load() {
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx := r.Context()
	var sendMu sync.Mutex
	event := func(v map[string]any) {
		b, _ := json.Marshal(v)
		sendMu.Lock()
		defer sendMu.Unlock()
		_ = ws.Write(ctx, websocket.MessageText, b)
	}
	deepgram := strings.HasSuffix(r.URL.Path, "/v1/speak")
	if !deepgram {
		event(map[string]any{"type": "ready", "session_id": "sess-1"})
	}
	var generation atomic.Int64
	lines := 0
	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		f.mu.Lock()
		f.received = append(f.received, fmt.Sprint(m["type"]))
		if _, has := m["flush"]; has {
			f.received = append(f.received, "FLUSH-IN-SPEAK")
		}
		f.mu.Unlock()
		if m["type"] == "speak" || m["type"] == "Speak" {
			f.mu.Lock()
			f.texts = append(f.texts, m["text"].(string))
			f.mu.Unlock()
			if m["flush"] == true {
				m["type"] = "flush"
			}
		}
		switch m["type"] {
		case "flush", "Flush": // like the real server with a one-sentence reply: nothing starts before this
			lines++
			if f.dropAfter > 0 && lines > f.dropAfter {
				return
			}
			if f.silent {
				continue
			}
			gen := generation.Add(1)
			go func() {
				time.Sleep(f.firstDelay)
				for i, size := range f.chunks {
					if i > 0 {
						time.Sleep(f.chunkGap)
					}
					if generation.Load() != gen {
						return
					}
					if !f.noAudio {
						sendMu.Lock()
						_ = ws.Write(ctx, websocket.MessageBinary, make([]byte, size))
						sendMu.Unlock()
					}
					if f.partEvery > 0 && !deepgram && (i+1)%f.partEvery == 0 && i+1 < len(f.chunks) {
						event(map[string]any{"type": "segment_done", "ttfa_ms": 12.0})
					}
				}
				if deepgram {
					event(map[string]any{"type": "Flushed"})
					return
				}
				if f.warning != "" {
					event(map[string]any{"type": "warning", "warn_code": f.warning, "warn_msg": "something was lost"})
				}
				event(map[string]any{"type": "segment_done", "ttfa_ms": 12.0, "cached": f.cached})
				event(map[string]any{"type": "flushed"})
			}()
		case "cancel":
			generation.Add(1)
			time.Sleep(f.cancelDelay)
			event(map[string]any{"type": "cleared"})
		case "Clear":
			generation.Add(1)
			event(map[string]any{"type": "Cleared"})
		case "close", "Close":
			_ = ws.Close(websocket.StatusNormalClosure, "")
			return
		}
	}
}

func serve(t *testing.T, f *fakeTTS) string {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return srv.URL + "/v1/audio/speech"
}

func dialFake(t *testing.T, f *fakeTTS, protocol string) *simConn {
	t.Helper()
	target, header, err := streamTarget("chatterbox", protocol, ProviderConfig{
		URL: serve(t, f), APIKey: "secret", BodyTemplate: `{"input":"{{text}}","voice":"hannah"}`})
	if err != nil {
		t.Fatal(err)
	}
	c, err := dialSim(context.Background(), target, header, protocol, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.ws.CloseNow() })
	return c
}

func far() time.Time { return time.Now().Add(time.Minute) }

func near(t *testing.T, what string, got, want, tolerance time.Duration) {
	t.Helper()
	if got < want-tolerance || got > want+tolerance {
		t.Errorf("%s = %v, want %v +-%v", what, got, want, tolerance)
	}
}

func TestStreamURL(t *testing.T) {
	for _, c := range []struct{ base, protocol, want string }{
		{"https://h:8444/v1/audio/speech", "sessions", "wss://h:8444/v1/sessions?encoding=mulaw&sample_rate=8000&voice=hannah"},
		{"https://h:8444/v1/audio/speech", "deepgram", "wss://h:8444/v1/speak?encoding=mulaw&model=hannah&sample_rate=8000"},
		{"https://h:8444", "sessions", "wss://h:8444/v1/sessions?encoding=mulaw&sample_rate=8000&voice=hannah"},
		{"http://h/tts/v1/speak", "sessions", "ws://h/tts/v1/sessions?encoding=mulaw&sample_rate=8000&voice=hannah"},
	} {
		if got, err := streamURL(c.base, c.protocol, "hannah"); err != nil || got != c.want {
			t.Errorf("streamURL(%q, %s) = %q, %v; want %q", c.base, c.protocol, got, err, c.want)
		}
	}
	if _, err := streamURL("tts.example.com/v1", "sessions", ""); err == nil {
		t.Error("a URL without http(s):// should be refused")
	}
}

func TestSmoothLine(t *testing.T) {
	for _, protocol := range []string{"sessions", "deepgram"} {
		t.Run(protocol, func(t *testing.T) {
			f := &fakeTTS{firstDelay: 200 * time.Millisecond, chunks: []int{4000, 4000}}
			c := dialFake(t, f, protocol)
			begin := time.Now()
			r := c.speak(context.Background(), "hello", 0, far())
			if r.err != "" || r.gaps != 0 {
				t.Fatalf("unexpected result: %+v", r)
			}
			near(t, "first audio", r.first, 200*time.Millisecond, 80*time.Millisecond)
			near(t, "played", r.played, time.Second, time.Millisecond)
			// Audio arrives instantly but must be *heard* in real time.
			near(t, "line duration", time.Since(begin), 1260*time.Millisecond, 120*time.Millisecond)
			if f.auth != "Bearer secret" {
				t.Errorf("auth header = %q", f.auth)
			}
			if strings.Contains(f.paths[0], "secret") {
				t.Error("the API key must not be in the URL")
			}
		})
	}
}

func TestGapIsMeasured(t *testing.T) {
	// 0.5 s of audio, then nothing for 1 s: silence from 0.56 s (0.5 + buffer) to 1 s.
	c := dialFake(t, &fakeTTS{chunks: []int{4000, 4000}, chunkGap: time.Second}, "sessions")
	r := c.speak(context.Background(), "hello", 0, far())
	if r.gaps != 1 || r.gapsBetween != 0 || r.err != "" {
		t.Fatalf("want exactly one gap, inside a sentence, got %+v", r)
	}
	near(t, "gap", r.gapTotal, 440*time.Millisecond, 80*time.Millisecond)
	near(t, "played", r.played, time.Second, time.Millisecond)
}

func TestGapBetweenSentences(t *testing.T) {
	// The first sentence is done (segment_done), and the second comes after it has finished playing.
	c := dialFake(t, &fakeTTS{chunks: []int{4000, 4000}, chunkGap: time.Second, partEvery: 1}, "sessions")
	r := c.speak(context.Background(), "Sure. Here it is.", 0, far())
	if r.gaps != 1 || r.gapsBetween != 1 || r.err != "" {
		t.Fatalf("want one gap between sentences, got %+v", r)
	}
	tr := newLineTrace(r, c.session, 1, 1, "Sure. Here it is.", testOptions())
	if tr.GapsBetween != 1 || tr.Result != "gaps" {
		t.Errorf("trace: %+v", tr)
	}
}

func TestNetworkIsNotCounted(t *testing.T) {
	o := testOptions() // 500 ms limit
	for _, c := range []struct {
		first, ping           time.Duration
		late, lateOnlyFromHere bool
	}{
		{400 * ms, 150 * ms, false, false},
		{600 * ms, 150 * ms, false, true}, // 450 ms without the network
		{700 * ms, 150 * ms, true, false}, // 550 ms without the network
		{600 * ms, 0, true, false},        // the network is unknown, so all of it counts
	} {
		r := lineResult{started: true, first: c.first, pingUs: c.ping.Microseconds()}
		if r.late(o) != c.late || r.lateFromHere(o) != c.lateOnlyFromHere {
			t.Errorf("first %v, ping %v: late %v, only from here %v", c.first, c.ping, r.late(o), r.lateFromHere(o))
		}
		s := &simStep{heard: map[int64]bool{}, errors: map[string]int{}}
		s.addLine(1, r, 0, o)
		if s.late != b2i(c.late) || s.netLate != b2i(c.lateOnlyFromHere) || s.noNet[0] != (c.first-c.ping).Milliseconds() {
			t.Errorf("first %v, ping %v: step counted late %d, network %d, without network %v", c.first, c.ping, s.late, s.netLate, s.noNet)
		}
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestRealTimeStreamHasNoGaps(t *testing.T) {
	// 100 ms frames sent every ~85 ms keep ahead of playback.
	chunks := make([]int, 10)
	for i := range chunks {
		chunks[i] = 800
	}
	c := dialFake(t, &fakeTTS{chunks: chunks, chunkGap: 80 * time.Millisecond}, "sessions")
	if r := c.speak(context.Background(), "hello", 0, far()); r.gaps != 0 || r.err != "" {
		t.Fatalf("unexpected gaps: %+v", r)
	}
}

func TestBargeInThenNextLine(t *testing.T) {
	for _, protocol := range []string{"sessions", "deepgram"} {
		t.Run(protocol, func(t *testing.T) {
			c := dialFake(t, &fakeTTS{chunks: []int{8000, 8000, 8000}, chunkGap: 400 * time.Millisecond}, protocol)
			r := c.speak(context.Background(), "long line", 500*time.Millisecond, far())
			if !r.stopMeasured || r.err != "" {
				t.Fatalf("barge-in not measured: %+v", r)
			}
			near(t, "heard before the interruption", r.played, 440*time.Millisecond, 80*time.Millisecond)
			if r = c.speak(context.Background(), "next", 0, far()); r.err != "" || !r.started {
				t.Fatalf("the line after a barge-in failed: %+v", r)
			}
		})
	}
}

func TestHangUpNeverHidesASlowLine(t *testing.T) {
	// The call should end after 100 ms, but first audio takes 600 ms. That wait must still be recorded.
	c := dialFake(t, &fakeTTS{firstDelay: 600 * time.Millisecond, chunks: []int{8000}}, "sessions")
	r := c.speak(context.Background(), "hello", 0, time.Now().Add(100*time.Millisecond))
	if !r.hungUp {
		t.Fatalf("want a hang-up, got %+v", r)
	}
	near(t, "first audio", r.first, 600*time.Millisecond, 100*time.Millisecond)
}

func TestHangUpDuringAStallCountsTheGap(t *testing.T) {
	c := dialFake(t, &fakeTTS{chunks: []int{800, 800}, chunkGap: 5 * time.Second}, "sessions")
	r := c.speak(context.Background(), "hello", 0, time.Now().Add(600*time.Millisecond))
	if !r.hungUp || r.gaps != 1 {
		t.Fatalf("want a hang-up with one gap, got %+v", r)
	}
}

func TestLineFailures(t *testing.T) {
	old := lineTimeout
	lineTimeout = 300 * time.Millisecond
	defer func() { lineTimeout = old }()
	for name, c := range map[string]struct {
		f    *fakeTTS
		want string
	}{
		"no audio": {&fakeTTS{chunks: []int{800}, noAudio: true}, "without any audio"},
		"silent":   {&fakeTTS{silent: true}, "No audio within"},
		"stalled":  {&fakeTTS{chunks: []int{800, 800}, chunkGap: 2 * time.Second}, "never finished"},
	} {
		t.Run(name, func(t *testing.T) {
			r := dialFake(t, c.f, "sessions").speak(context.Background(), "hello", 0, far())
			if !strings.Contains(r.err, c.want) {
				t.Errorf("err = %q, want it to contain %q", r.err, c.want)
			}
		})
	}
	t.Run("dropped", func(t *testing.T) {
		c := dialFake(t, &fakeTTS{chunks: []int{800}, dropAfter: 1}, "sessions")
		_ = c.speak(context.Background(), "one", 0, far())
		if r := c.speak(context.Background(), "two", 0, far()); !strings.Contains(r.err, "dropped") {
			t.Errorf("err = %q", r.err)
		}
	})
}

func TestEachReplyIsFollowedByOneSeparateFlush(t *testing.T) {
	for protocol, want := range map[string]string{"sessions": "speak flush speak flush", "deepgram": "Speak Flush Speak Flush"} {
		f := &fakeTTS{chunks: []int{800}}
		c := dialFake(t, f, protocol)
		for range 2 {
			if r := c.speak(context.Background(), "hello", 0, far()); r.err != "" {
				t.Fatalf("%s: %s", protocol, r.err)
			}
		}
		f.mu.Lock()
		if got := strings.Join(f.received, " "); got != want {
			t.Errorf("%s sent %q, want %q", protocol, got, want)
		}
		f.mu.Unlock()
	}
}

func TestLineTrace(t *testing.T) {
	c := dialFake(t, &fakeTTS{firstDelay: 300 * time.Millisecond, chunks: []int{800}}, "sessions")
	c.ping(context.Background())
	text := `[[seed: 5]] [[style: calm]] Sure, I can help. <break time="300ms"/> It costs AED 1,250.75 today [chuckle] okay?`
	r := c.speak(context.Background(), text, 0, far())
	o := testOptions()
	o.MaxWaitMs = 200
	tr := newLineTrace(r, c.session, 1, 4, text, o)
	if tr.Session != "sess-1" || tr.Result != "late" || tr.Line != 4 || tr.Chars != len(text) ||
		tr.SpokenChars != len("Sure, I can help. It costs AED 1,250.75 today okay?") || tr.FirstSentence != len("Sure, I can help.") {
		t.Errorf("unexpected trace: %+v", tr)
	}
	parse := func(s string) time.Time {
		v, err := time.Parse("2006-01-02T15:04:05.000Z", s)
		if err != nil {
			t.Fatalf("bad UTC time %q", s)
		}
		return v
	}
	sent, flush, audio, done := parse(tr.TextSentAt), parse(tr.FlushSentAt), parse(tr.FirstAudioAt), parse(tr.FlushedAt)
	if flush.Before(sent) || audio.Before(flush) || done.Before(audio) {
		t.Errorf("times out of order: %+v", tr)
	}
	near(t, "age of the UTC timestamp", time.Since(sent), time.Second, time.Second)
	near(t, "audio - text", audio.Sub(sent), time.Duration(*tr.WaitMs)*time.Millisecond, 3*time.Millisecond)
	if *tr.OutsideMs != *tr.WaitMs-12 || tr.PingMs == nil {
		t.Errorf("outside/ping wrong: %+v", tr)
	}
}

func TestOneCallCheck(t *testing.T) {
	t.Parallel()
	f := &fakeTTS{firstDelay: 20 * time.Millisecond, chunks: []int{400}}
	var lines []string
	for i := range 30 {
		lines = append(lines, fmt.Sprintf("Sure. This is line %d.", i))
	}
	o := testOptions()
	o.SingleCall, o.Fresh, o.BargePct, o.MinCallS, o.MaxCallS = true, false, 100, 1, 1 // neither barge-in nor call length may apply
	p, err := newSimPhase("chatterbox", "sessions", ProviderConfig{URL: serve(t, f)}, []string{"Hello."}, lines, []int{1}, o)
	if err != nil {
		t.Fatal(err)
	}
	p.run(context.Background())
	st := p.snapshot().Steps[0]
	if st.Status != "passed" || st.Lines != 31 || st.Planned != 31 || st.BargeIns != 0 || len(p.steps[0].trace) != 31 {
		t.Fatalf("unexpected result: %+v (%d traced)", st, len(p.steps[0].trace))
	}
	seen := map[string]bool{}
	for _, text := range f.texts {
		seen[text] = true
	}
	if len(f.paths) != 1 || len(seen) != 31 || f.texts[0] != "Hello." {
		t.Errorf("want 31 different lines on 1 connection, got %d on %d", len(seen), len(f.paths))
	}

	f = &fakeTTS{chunks: []int{400}, dropAfter: 5}
	p, _ = newSimPhase("chatterbox", "sessions", ProviderConfig{URL: serve(t, f)}, []string{"Hello."}, lines, []int{1}, o)
	p.run(context.Background())
	if st = p.snapshot().Steps[0]; st.Status != "failed" || !strings.Contains(fmt.Sprint(st.Reasons), "ended after 6 of 31") || len(f.paths) != 1 {
		t.Errorf("a dropped call must fail and not be redialled: %+v", st)
	}
}

func TestOneCallCheckNeedsEnoughDifferentLines(t *testing.T) {
	o := testOptions()
	o.SingleCall, o.MinCallS, o.MaxCallS, o.HoldS = true, 30, 60, 60
	body := func(n int) *simRequest {
		lines := []string{"Line 0."} // a repeat, which must not count
		for i := range n {
			lines = append(lines, fmt.Sprintf("Line %d.", i))
		}
		b, _ := json.Marshal(map[string]any{"options": o, "phases": []any{map[string]any{"provider": "chatterbox", "protocol": "sessions",
			"config": map[string]any{"url": "http://x"}, "openers": []string{"Hi."}, "lines": lines}}})
		var r simRequest
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		return &r
	}
	if _, err := body(98).build(); err == nil || !strings.Contains(err.Error(), "only 99") {
		t.Errorf("99 different lines should be refused, got %v", err)
	}
	if _, err := body(99).build(); err != nil {
		t.Errorf("100 different lines should be accepted: %v", err)
	}
}

func TestLoadStepsKeepOnlyProblemLines(t *testing.T) {
	s := &simStep{calls: 7}
	for i := range maxTracedLines + 50 {
		s.addTrace(LineTrace{Result: "ok", Line: i}, false)
		s.addTrace(LineTrace{Result: "late", Line: i}, false)
	}
	if len(s.trace) != maxTracedLines || s.trace[0].Result != "late" || s.trace[0].Calls != 7 {
		t.Errorf("kept %d lines, first %+v", len(s.trace), s.trace[0])
	}
}

func testOptions() SimOptions {
	// Short versions of real values; validate() would refuse them, but the engine doesn't care.
	return SimOptions{MinCallS: 2, MaxCallS: 4, TalkPct: 70, MaxWaitMs: 500, GoodPct: 95,
		RampS: 0.5, HoldS: 4, Fresh: true, StopOnFail: true}
}

func runPhase(t *testing.T, f *fakeTTS, steps []int, o SimOptions) SimPhaseSnapshot {
	t.Helper()
	p, err := newSimPhase("chatterbox", "sessions", ProviderConfig{URL: serve(t, f)},
		[]string{"Hi, this is Aria."}, []string{"Line one.", "Line two.", "Line three."}, steps, o)
	if err != nil {
		t.Fatal(err)
	}
	p.run(context.Background())
	for deadline := time.Now().Add(2 * time.Second); f.open.Load() > 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if n := f.open.Load(); n != 0 {
		t.Errorf("%d calls left open on the server", n)
	}
	return p.snapshot()
}

func TestHealthyServerPasses(t *testing.T) {
	t.Parallel()
	f := &fakeTTS{firstDelay: 100 * time.Millisecond, chunks: []int{4000}}
	s := runPhase(t, f, []int{30, 10}, testOptions()) // steps are sorted
	if s.Passed != 30 || s.FailedAt != 0 || s.Steps[0].Calls != 10 {
		t.Fatalf("want 30 calls to pass: %+v", s)
	}
	last := s.Steps[1]
	if last.OpenAvg < 28.5 || last.OpenAvg > 30 || f.peak.Load() > 30 {
		t.Errorf("want a steady 30 calls, got avg %.1f, server peak %d", last.OpenAvg, f.peak.Load())
	}
	if last.TalkPct == nil || *last.TalkPct < 55 || *last.TalkPct > 70 {
		t.Errorf("agent talk share = %v", last.TalkPct)
	}
	seen := map[string]bool{}
	for _, text := range f.texts {
		if !strings.HasPrefix(text, "[[seed: ") || seen[text] {
			t.Fatalf("text not made unique: %q", text)
		}
		seen[text] = true
	}
}

func TestSlowServerFailsAndStops(t *testing.T) {
	t.Parallel()
	s := runPhase(t, &fakeTTS{firstDelay: 800 * time.Millisecond, chunks: []int{4000}}, []int{5, 10}, testOptions())
	if s.Passed != 0 || s.FailedAt != 5 || s.Steps[1].Status != "skipped" {
		t.Fatalf("want a failure at 5 calls and 10 skipped: %+v", s)
	}
	if st := s.Steps[0]; st.Late != st.Lines || st.Lines == 0 {
		t.Errorf("every line should be late: %+v", st)
	}
}

func TestCallLimitFails(t *testing.T) {
	t.Parallel()
	s := runPhase(t, &fakeTTS{firstDelay: 50 * time.Millisecond, chunks: []int{4000}, maxOpen: 5}, []int{5, 10}, testOptions())
	if s.Passed != 5 || s.FailedAt != 10 {
		t.Fatalf("want 5 to pass and 10 to fail: %+v", s)
	}
	if st := s.Steps[1]; st.CallsFailed == 0 || !strings.Contains(fmt.Sprint(st.Errors), "HTTP 429") ||
		!strings.Contains(fmt.Sprint(st.Reasons), "never reached") {
		t.Errorf("the refusal should be explained: %+v", st)
	}
}

func TestCachedLinesAreCounted(t *testing.T) {
	t.Parallel()
	o := testOptions()
	o.Fresh = false
	s := runPhase(t, &fakeTTS{chunks: []int{4000}, cached: true}, []int{3}, o)
	if st := s.Steps[0]; st.Cached == 0 || st.Cached > st.Lines || len(st.FirstMs) == 0 {
		t.Errorf("cached lines not counted: %+v", st)
	}
}

func TestStopEndsQuickly(t *testing.T) {
	t.Parallel()
	f := &fakeTTS{chunks: []int{80000}}
	p, err := newSimPhase("chatterbox", "sessions", ProviderConfig{URL: serve(t, f)}, []string{"Hi."}, []string{"Line."}, []int{20, 40}, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(1500*time.Millisecond, cancel)
	begin := time.Now()
	p.run(ctx)
	if took := time.Since(begin); took > 3*time.Second {
		t.Errorf("stopping took %v", took)
	}
	s := p.snapshot()
	if s.Status != "stopped" || s.Steps[0].Status != "stopped" || s.Steps[1].Status != "skipped" || s.Steps[0].LinesFailed != 0 {
		t.Errorf("a stopped run should not count failures: %+v", s)
	}
}

func TestFirstAudioIgnoresHeadersAndWAVHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wav := pcmToWAV(make([]byte, 4800), 24000)
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(wav[:44])
		w.(http.Flusher).Flush()
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write(wav[44:])
	}))
	defer srv.Close()
	res, err := synthesize(context.Background(), "chatterbox", ProviderConfig{URL: srv.URL, BodyTemplate: `{"input":"{{text}}"}`}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if res.TTFBMs < 290 {
		t.Errorf("first audio reported after %d ms, but sound only started after 300 ms", res.TTFBMs)
	}
}

func TestFirstLineIsJudgedWithoutTheNetwork(t *testing.T) {
	t.Parallel()
	o := testOptions()
	o.MinCallS, o.MaxCallS, o.HoldS = 1, 1, 1
	// Slow lines, so every line is traced (only lines that were not ok are, outside a one-call check).
	p, err := newSimPhase("chatterbox", "sessions", ProviderConfig{URL: serve(t, &fakeTTS{firstDelay: 600 * ms, chunks: []int{400}})},
		[]string{"Hi, this is Aria."}, []string{"Line one.", "Line two."}, []int{1}, o)
	if err != nil {
		t.Fatal(err)
	}
	p.run(context.Background())
	firsts := 0
	for _, tr := range p.steps[0].trace {
		if tr.Line != 1 {
			continue
		}
		firsts++
		if tr.PingMs == nil || tr.NoNetMs == nil || tr.WaitMs == nil {
			t.Fatalf("line 1 has no network measurement: %+v", tr)
		}
		if want := *tr.WaitMs - int64(*tr.PingMs+0.5); *tr.NoNetMs < want-1 || *tr.NoNetMs > want+1 || *tr.NoNetMs < 0 {
			t.Errorf("line 1: withoutNetworkMs %d, want waitMs %d - pingMs %.1f", *tr.NoNetMs, *tr.WaitMs, *tr.PingMs)
		}
	}
	if firsts == 0 {
		t.Fatal("no first line was traced")
	}
}
