package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// liveOptions are short versions of "Match live app" settings.
func liveOptions() SimOptions {
	o := testOptions()
	o.LiveApp, o.AudioRate, o.RingS, o.AnsweredPct, o.Fillers, o.HTTPPct = true, 24000, 0.6, 100, 3, 0
	return o
}

func livePhase(t *testing.T, f *fakeTTS, voices []string, calls int, o SimOptions) *SimPhase {
	t.Helper()
	p := voicePhase(t, f, "sessions", voices, []int{calls}, o)
	if err := p.setLive(); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLiveAppTraffic(t *testing.T) {
	t.Parallel()
	f := &fakeTTS{firstDelay: 50 * ms, chunks: []int{24000}}
	p := livePhase(t, f, tenVoices, 10, liveOptions())
	p.run(context.Background())
	st := p.snapshot().Steps[0]
	if st.Status != "passed" || st.OpenAvg < 9.5 {
		t.Fatalf("want a pass with 10 calls talking: %+v", st)
	}
	for _, path := range f.paths {
		u, _ := url.Parse(path)
		q := u.Query()
		if q.Get("encoding") != "linear16" || q.Get("sample_rate") != "24000" || q.Get("voice") == "" {
			t.Fatalf("not the live app's connection: %s", path)
		}
	}
	// One message holds the whole line and its flush.
	if !slices.Contains(f.received, "FLUSH-IN-SPEAK") || slices.Contains(f.received, "flush") {
		t.Errorf("want speak with flush, and no separate flush: %v", f.received[:min(len(f.received), 10)])
	}
	fillers, greetings := 0, 0
	for _, raw := range f.bodies {
		var b map[string]any
		_ = json.Unmarshal([]byte(raw), &b)
		if b["response_format"] != "pcm" || b["sample_rate"] != 24000.0 || b["stream"] != true || !slices.Contains(tenVoices, fmt.Sprint(b["voice"])) {
			t.Fatalf("not the live app's request: %s", raw)
		}
		text := fmt.Sprint(b["input"])
		if !strings.HasPrefix(text, "[[seed: ") {
			t.Errorf("Fresh audio must apply over HTTP too: %q", text)
		}
		if strings.HasSuffix(text, "Hi.") {
			greetings++
		} else {
			fillers++
		}
	}
	if greetings < 10 || fillers < greetings*2 || fillers > greetings*3 {
		t.Errorf("%d greetings and %d fillers over HTTP", greetings, fillers)
	}
	if st.AheadLines == 0 || st.AheadFailed != 0 || st.AheadFirstMs["p50"] < 40 {
		t.Errorf("HTTP results: %+v", st)
	}
	for _, r := range p.steps[0].recs {
		if r.moment == momentFirst {
			t.Fatal("a greeting made over HTTP must not be counted as a streamed line")
		}
	}
	if st.SessionsPeak <= int(st.OpenPeak) {
		t.Errorf("ringing calls also hold sessions: %d open at most, %d sessions", st.OpenPeak, st.SessionsPeak)
	}
}

func TestLiveAppSaysALineLiveWhenHTTPFails(t *testing.T) {
	for name, c := range map[string]struct {
		f    *fakeTTS
		want string
	}{
		"refused":       {&fakeTTS{chunks: []int{4800}, httpStatus: 503}, "HTTP 503"},
		"unknown audio": {&fakeTTS{chunks: []int{4800}, httpPlain: true}, "X-Sample-Rate"},
		"too slow":      {&fakeTTS{chunks: []int{4800}, httpDelay: 2 * time.Second}, "No audio within 1.2s"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := liveOptions()
			o.MinCallS, o.MaxCallS, o.HoldS = 3, 4, 7 // long enough for new calls to start while measuring
			p := livePhase(t, c.f, []string{"sarah"}, 4, o)
			p.run(context.Background())
			st := p.snapshot().Steps[0]
			if st.Status != "passed" || st.AheadLines == 0 || st.AheadFailed != st.AheadLines || !strings.Contains(fmt.Sprint(st.Errors), c.want) {
				t.Fatalf("want every HTTP request to fail with %q, and a pass: %+v", c.want, st)
			}
			greeted := slices.ContainsFunc(c.f.texts, func(s string) bool { return strings.HasSuffix(s, "Hi.") })
			if !greeted || st.SaidLive == 0 {
				t.Errorf("the greeting should have been said over the call's connection (%d said live)", st.SaidLive)
			}
		})
	}
}

func TestRepliesOverHTTP(t *testing.T) {
	t.Parallel()
	o := liveOptions()
	o.Fillers, o.HTTPPct = 0, 100
	f := &fakeTTS{chunks: []int{4800}}
	p := livePhase(t, f, []string{"sarah"}, 3, o)
	p.run(context.Background())
	if len(f.texts) != 0 || len(f.bodies) < 6 {
		t.Errorf("%d lines over the connection and %d over HTTP", len(f.texts), len(f.bodies))
	}
	if st := p.snapshot().Steps[0]; st.AheadLines == 0 || st.Lines != 0 || !strings.Contains(fmt.Sprint(st.Reasons), "No line") {
		t.Errorf("nothing was streamed, so there is nothing to judge: %+v", st)
	}
}

func TestLiveAppReplacesTheConnectionAfterASlowCancel(t *testing.T) {
	t.Parallel()
	o := liveOptions()
	o.RingS, o.Fillers, o.BargePct, o.MinCallS, o.MaxCallS, o.HoldS = 0, 0, 100, 8, 9, 6
	// Refusing HTTP lines makes the session say the greeting too, so there is a line to interrupt early on.
	f := &fakeTTS{chunks: []int{48000, 48000, 48000, 48000, 48000}, chunkGap: 900 * ms, cancelDelay: 3 * time.Second, httpStatus: 503}
	p := livePhase(t, f, []string{"sarah", "finn"}, 2, o)
	p.run(context.Background())
	st := p.snapshot().Steps[0]
	if st.SlowStops == 0 || st.CallsFailed != 0 || st.LinesFailed != 0 || st.MovedCalls != 0 {
		t.Fatalf("want replaced connections and nothing else wrong: %+v", st)
	}
	voiceOf, lines := map[int64]string{}, map[int64]int{}
	for _, r := range p.steps[0].recs {
		if v, ok := voiceOf[r.call]; ok && v != r.voice {
			t.Errorf("call %d changed from %s to %s", r.call, v, r.voice)
		}
		voiceOf[r.call] = r.voice
		lines[r.call]++
	}
	if len(f.paths) <= len(voiceOf) || !slices.ContainsFunc([]int64{1, 2}, func(c int64) bool { return lines[c] > 1 }) {
		t.Errorf("the call should go on over a new connection: %d connections, lines per call %v", len(f.paths), lines)
	}
}

func TestLiveAppSendsNoCancelOnceAllAudioHasCome(t *testing.T) {
	for _, live := range []bool{true, false} {
		f := &fakeTTS{chunks: []int{48000}}
		c := dialFake(t, f, "sessions")
		c.live = live
		if live {
			c.bytesPerSecond = 48000
		}
		r := c.speak(context.Background(), "hello", 500*ms, far())
		if r.err != "" || !r.interrupted || r.replace {
			t.Fatalf("live=%v: %+v", live, r)
		}
		f.mu.Lock()
		if slices.Contains(f.received, "cancel") == live {
			t.Errorf("live=%v sent %v", live, f.received)
		}
		f.mu.Unlock()
	}
}

func TestLiveAudioRate(t *testing.T) {
	c := dialFake(t, &fakeTTS{chunks: []int{24000, 24000}}, "sessions")
	c.live, c.bytesPerSecond = true, 48000
	r := c.speak(context.Background(), "hello", 0, far())
	near(t, "played", r.played, time.Second, time.Millisecond)
}

func TestUnansweredCallsRingAndShareVoicesFairly(t *testing.T) {
	t.Parallel()
	o := liveOptions()
	o.AnsweredPct, o.Fillers = 50, 0
	f := &fakeTTS{chunks: []int{4800}}
	p := livePhase(t, f, []string{"sarah", "finn"}, 12, o)
	p.run(context.Background())
	st := p.snapshot().Steps[0]
	if st.Status != "passed" {
		t.Fatalf("%+v", st)
	}
	answered := int(p.nextVoice.Load()) // each answered call takes a turn
	if n := len(f.paths); n < answered*17/10 || n > answered*23/10 {
		t.Errorf("%d connections for %d answered calls, want about twice as many", n, answered)
	}
	for _, v := range st.Voices {
		if v.Calls == 0 {
			t.Errorf("no answered call used %s", v.Voice)
		}
	}
}

func TestLiveAppInARequest(t *testing.T) {
	build := func(edit func(*SimOptions), provider, protocol string) (*SimPhase, error) {
		o := SimOptions{MinCallS: 30, MaxCallS: 60, TalkPct: 70, MaxWaitMs: 500, GoodPct: 95, HoldS: 180,
			LiveApp: true, AudioRate: 16000, RingS: 15, AnsweredPct: 50, Fillers: 3, HTTPPct: 10}
		edit(&o)
		var lines []string
		for i := range 110 {
			lines = append(lines, fmt.Sprintf("Line %d.", i))
		}
		b, _ := json.Marshal(map[string]any{"options": o, "phases": []any{map[string]any{"provider": provider, "protocol": protocol,
			"config":  map[string]any{"url": "https://h:8444/v1/audio/speech", "apiKey": "k", "bodyTemplate": `{"voice":"hannah"}`},
			"openers": []string{"Hi."}, "lines": lines, "steps": []int{25}, "voices": []string{"sarah", "finn"}}}})
		var r simRequest
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		phases, err := r.build()
		if err != nil {
			return nil, err
		}
		if phases[0].Opts != r.Options {
			t.Error("the report must show the options that were used")
		}
		return phases[0], nil
	}
	same := func(*SimOptions) {}

	p, err := build(same, "chatterbox", "deepgram") // the live app only uses /v1/sessions
	if err != nil || !p.live || p.Protocol != "sessions" || p.bytesPerSecond != 32000 || p.speechURL != "https://h:8444/v1/audio/speech" {
		t.Fatalf("%v %+v", err, p)
	}
	for _, v := range p.voices {
		if !strings.Contains(v.target, "/v1/sessions?") || !strings.Contains(v.target, "encoding=linear16&sample_rate=16000&voice="+v.name) {
			t.Errorf("target = %s", v.target)
		}
	}
	if p, err = build(same, "deepgram", ""); err != nil || p.live || !strings.Contains(p.voices[0].target, "mulaw") {
		t.Errorf("Deepgram calls don't change: %v %+v", err, p)
	}
	for name, off := range map[string]func(*SimOptions){
		"off":       func(o *SimOptions) { o.LiveApp = false },
		"one call":  func(o *SimOptions) { o.SingleCall = true },
		"off, junk": func(o *SimOptions) { o.LiveApp, o.AudioRate = false, 7 },
	} {
		p, err = build(off, "chatterbox", "sessions")
		if err != nil || p.live || p.Opts.LiveApp || p.Opts.AudioRate != 0 || p.Opts.RingS != 0 || !strings.Contains(p.voices[0].target, "mulaw") {
			t.Errorf("%s: live settings must not apply, or look as if they did: %v %+v", name, err, p)
		}
	}
	for name, bad := range map[string]func(*SimOptions){
		"rate":     func(o *SimOptions) { o.AudioRate = 44100 },
		"ringing":  func(o *SimOptions) { o.RingS = 61 },
		"answered": func(o *SimOptions) { o.AnsweredPct = 0 },
		"fillers":  func(o *SimOptions) { o.Fillers = -1 },
		"HTTP":     func(o *SimOptions) { o.HTTPPct = 101 },
	} {
		if _, err = build(bad, "chatterbox", "sessions"); err == nil {
			t.Errorf("a wrong %s value should be refused", name)
		}
	}
}

func TestHTTPFailuresAreInTheAnalysis(t *testing.T) {
	a := analysed(t, 600, func(steps []*simStep) {
		steps[0].aheadLines, steps[0].aheadFailed = 400, 100
		steps[0].aheadCauses = map[string]int{causeServer: 100}
	}, map[int][]lineRec{75: steady(600, 10, 280, 120)})
	text := asJSON(a.Summary)
	if a.Level != "warn" || !strings.Contains(text, "100 of 400") || !strings.Contains(text, "HTTP") || a.Steps[0].AheadCauses[0].N != 100 {
		t.Errorf("%s: %s", a.Level, text)
	}
}
