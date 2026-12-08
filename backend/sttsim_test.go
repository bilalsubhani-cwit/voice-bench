package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// ------------------------------------------------------------------- audio and words

func TestMuLawRoundTrip(t *testing.T) {
	for _, s := range []int16{0, 1, -1, 100, -100, 1000, -1000, 12345, -12345, 32767, -32768} {
		got := muLawDecode(muLawEncode(s))
		if diff := math.Abs(float64(got) - float64(s)); diff > math.Max(16, math.Abs(float64(s))*0.07) {
			t.Errorf("%d came back as %d", s, got)
		}
	}
}

func tone(hz float64, rate int, seconds float64, amp float64) []int16 {
	out := make([]int16, int(float64(rate)*seconds))
	for i := range out {
		out[i] = int16(amp * math.Sin(2*math.Pi*hz*float64(i)/float64(rate)))
	}
	return out
}

func level(pcm []int16) float64 {
	var sum float64
	for _, s := range pcm {
		sum += float64(s) * float64(s)
	}
	return math.Sqrt(sum / float64(max(len(pcm), 1)))
}

// Speech-band sound survives a phone line; what a phone line can't carry is removed, not folded back.
func TestPhoneLine(t *testing.T) {
	voice := phoneLine(tone(440, 24000, 1, 8000), 24000)
	if len(voice) != 8000 {
		t.Fatalf("%d samples, want 8000", len(voice))
	}
	if l := level(voice[400 : len(voice)-400]); l < 5000 || l > 6300 { // 8000/√2 ≈ 5657
		t.Errorf("a 440 Hz tone came through at %.0f", l)
	}
	if l := level(phoneLine(tone(7000, 24000, 1, 8000), 24000)[400:7600]); l > 300 {
		t.Errorf("a 7 kHz tone, which a phone can't carry, came through at %.0f", l)
	}
	up := resample(voice, 8000, 16000)
	if len(up) != 16000 || math.Abs(level(up[800:15200])-level(voice[400:7600])) > 300 {
		t.Errorf("8 -> 16 kHz: %d samples at %.0f", len(up), level(up))
	}
}

func TestReadWAV(t *testing.T) {
	pcm := []int16{0, 1000, -1000, 32767}
	got, rate, err := readWAV(pcmToWAV(pcmBytes(pcm), 24000))
	if err != nil || rate != 24000 || fmt.Sprint(got) != fmt.Sprint(pcm) {
		t.Fatalf("%v %d %v", got, rate, err)
	}
	streamed := pcmToWAV(pcmBytes(pcm), 8000)
	copy(streamed[40:44], []byte{0xFF, 0xFF, 0xFF, 0xFF}) // the size a streaming server leaves open
	if got, _, err := readWAV(streamed); err != nil || len(got) != 4 {
		t.Errorf("streamed WAV: %v %v", got, err)
	}
	if _, _, err := readWAV([]byte("ID3 not a wav")); err == nil {
		t.Error("an MP3 was read as WAV")
	}
}

func TestTrimQuiet(t *testing.T) {
	quiet := make([]int16, 4000) // 0.5 s
	speech := tone(300, 8000, 1, 6000)
	got := trimQuiet(append(append(append([]int16{}, quiet...), speech...), quiet...), 8000)
	if n := len(got); n < 8000 || n > 8000+2*240+80 {
		t.Errorf("kept %d samples of 1 s of speech in 2 s", n)
	}
	if trimQuiet(quiet, 8000) != nil {
		t.Error("silence kept")
	}
}

func TestWordErrors(t *testing.T) {
	for _, c := range []struct {
		said, heard string
		errs, words int
	}{
		{"My zip code is seven five zero two one.", "My zip code is 75021", 0, 9},
		{"It's twenty five dollars.", "it is 25 dollars", 0, 5},
		{"OK, that's fine.", "Okay that is fine", 0, 4},
		{"My email is john.smith@gmail.com", "my email is john dot smith at gmail dot com", 0, 10},
		{"I don't want it", "I do want it", 1, 5},
		{"Please call me back tomorrow", "", 5, 5},
		{"yes", "yes yes", 1, 1},
		{"Three point five", "3.5", 0, 3},
		{"I paid forty five dollars.", "I paid $45.", 0, 5},
		{"It was on the twenty first of March, the fourth time.", "It was on the 21st of March, the 4th time.", 0, 12},
		{"My date of birth is the fourth of July, nineteen eighty two.", "My date of birth is the 4th of July, 1982.", 0, 13},
	} {
		if e, w := wordErrors(c.said, c.heard); e != c.errs || w != c.words {
			t.Errorf("%q / %q: %d errors in %d words, want %d in %d (%v / %v)", c.said, c.heard, e, w, c.errs, c.words,
				normWords(c.said), normWords(c.heard))
		}
	}
}

func TestOwnSocketURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://stt.example:9001/v1/audio/transcriptions/realtime": "wss://stt.example:9001/v1/audio/transcriptions/realtime?intent=transcription&model=nemotron-en",
		"ws://10.0.0.5:9101/x?model=other":                          "ws://10.0.0.5:9101/x?intent=transcription&model=other",
		"wss://api.openai.com/v1/realtime":                          "wss://api.openai.com/v1/realtime?intent=transcription",
	} {
		if got, err := ownSocketURL(in, "nemotron-en"); err != nil || got != want {
			t.Errorf("%s: %s %v", in, got, err)
		}
	}
	if _, err := ownSocketURL("ftp://x/y", "m"); err == nil {
		t.Error("ftp accepted")
	}
}

// ------------------------------------------------------------------- fake servers

// fakeSTT speaks our own STT's protocol. It answers every commit with the words of the line it was sent
// (it is told them in order), after delay.
type fakeSTT struct {
	said     []string
	delay    time.Duration
	noFinal  bool   // never answers a commit
	refuse   int    // HTTP status to refuse new calls with
	wantKey  string // the Authorization header it expects
	rate     atomic.Int64
	commits  atomic.Int64
	appends  atomic.Int64
	open     atomic.Int64
	keyInURL atomic.Bool
	next     atomic.Int64
}

func (f *fakeSTT) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("key") || r.URL.Query().Has("api_key") {
		f.keyInURL.Store(true)
	}
	if f.refuse != 0 {
		w.WriteHeader(f.refuse)
		_, _ = w.Write([]byte(`{"error":{"code":"server_busy","message":"too many sessions"}}`))
		return
	}
	if r.Header.Get("Authorization") != f.wantKey || r.URL.Query().Get("intent") != "transcription" {
		w.WriteHeader(401)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	f.open.Add(1)
	defer f.open.Add(-1)
	ws.SetReadLimit(1 << 20)
	ctx := r.Context()
	var mu sync.Mutex
	send := func(v any) {
		b, _ := json.Marshal(v)
		mu.Lock()
		defer mu.Unlock()
		_ = ws.Write(ctx, websocket.MessageText, b)
	}
	audio := 0
	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var ev struct {
			Type    string `json:"type"`
			Audio   string `json:"audio"`
			Session struct {
				Audio struct {
					Input struct {
						Format struct {
							Rate int `json:"rate"`
						} `json:"format"`
					} `json:"input"`
				} `json:"audio"`
			} `json:"session"`
		}
		_ = json.Unmarshal(data, &ev)
		switch ev.Type {
		case "session.update":
			f.rate.Store(int64(ev.Session.Audio.Input.Format.Rate))
		case "input_audio_buffer.append":
			pcm, _ := base64.StdEncoding.DecodeString(ev.Audio)
			f.appends.Add(1)
			var loud float64
			for i := 0; i+1 < len(pcm); i += 2 {
				loud = max(loud, math.Abs(float64(int16(uint16(pcm[i])|uint16(pcm[i+1])<<8))))
			}
			if loud > 1000 {
				if audio++; audio == 4 {
					send(map[string]any{"type": "conversation.item.input_audio_transcription.delta", "delta": "partial"})
				}
			}
		case "input_audio_buffer.commit":
			f.commits.Add(1)
			if audio == 0 {
				send(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "code": "input_audio_buffer_commit_empty"}})
				continue
			}
			audio = 0
			if f.noFinal {
				continue
			}
			text := f.said[int(f.next.Add(1)-1)%len(f.said)]
			go func() {
				time.Sleep(f.delay)
				send(map[string]any{"type": "conversation.item.input_audio_transcription.completed", "transcript": text})
			}()
		}
	}
}

// testClips are tones standing in for speech; every line is the same so the fake knows what was said.
func testClips(text string, n int) []*sttClip {
	var out []*sttClip
	for range n {
		out = append(out, &sttClip{text: text, voice: "test", pcm8: tone(300, phoneRate, 0.4, 6000)})
	}
	return out
}

func shortTalk(t *testing.T) {
	t.Helper()
	old := []float64{agentFirstMinS, agentFirstMaxS, agentGapMinS, agentGapMaxS}
	oldGiveUp := sttGiveUpAfter
	agentFirstMinS, agentFirstMaxS, agentGapMinS, agentGapMaxS = 0.1, 0.2, 0.3, 0.5
	sttGiveUpAfter = 2 * time.Second
	t.Cleanup(func() {
		agentFirstMinS, agentFirstMaxS, agentGapMinS, agentGapMaxS = old[0], old[1], old[2], old[3]
		sttGiveUpAfter = oldGiveUp
	})
}

func testOpts() SttOptions {
	return SttOptions{MinCallS: 3, MaxCallS: 3.5, CommitMs: 300, FinalizeMs: 800, MaxReplyMs: 400, GoodPct: 90, MaxWerPct: 20,
		RampS: 0, HoldS: 3}
}

func runSttPhase(t *testing.T, target SttTarget, o SttOptions, text string) (*sttPhase, SttStepSnapshot) {
	t.Helper()
	p, err := newSttPhase(target, o)
	if err != nil {
		t.Fatal(err)
	}
	p.setClips(testClips(text, 3))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p.run(ctx)
	return p, p.snapshot().Steps[0]
}

// ------------------------------------------------------------------- calls

func TestOwnSTTCalls(t *testing.T) {
	shortTalk(t)
	f := &fakeSTT{said: []string{"Yes, that's right."}, delay: 50 * time.Millisecond, wantKey: "Bearer sk-test"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	p, s := runSttPhase(t, SttTarget{Provider: "own", URL: srv.URL, APIKey: "sk-test", Model: "nemotron-en", Steps: []int{2}},
		testOpts(), "yes that is right")
	if s.Status != "passed" || s.Turns < 4 || s.Good != s.Turns || s.CallsFailed != 0 {
		t.Fatalf("%+v", s)
	}
	if *s.WordErrPct != 0 || s.Words != 4*s.Turns {
		t.Errorf("word errors %v%% in %d words", *s.WordErrPct, s.Words)
	}
	if p50 := s.ReplyMs["p50"]; p50 < 45 || p50 > 150 {
		t.Errorf("reply p50 %d ms, the server took 50", p50)
	}
	if a := s.AfterMs["p50"]; a < 330 || a > 500 {
		t.Errorf("caller stopped -> words p50 %d ms, want 300 ms wait + 50 ms", a)
	}
	if s.PartialMs["p50"] == 0 || s.UploadMbps == nil || s.ConnectMs["p50"] < 0 {
		t.Errorf("partial %v, upload %v", s.PartialMs, s.UploadMbps)
	}
	if f.rate.Load() != 16000 || f.keyInURL.Load() {
		t.Errorf("rate %d, key in URL %v", f.rate.Load(), f.keyInURL.Load())
	}
	for wait := 0; f.open.Load() != 0 && wait < 20; wait++ { // the server sees the hang-up a moment later
		time.Sleep(50 * time.Millisecond)
	}
	if f.open.Load() != 0 || p.open.Load() != 0 {
		t.Errorf("calls still open: server %d, ours %d", f.open.Load(), p.open.Load())
	}
	// About one piece of audio every 50 ms for each call, never a burst.
	if perCall := float64(f.appends.Load()) / 2 / (s.MeasuredS + 3); perCall > 25 {
		t.Errorf("%.1f pieces of audio a second per call", perCall)
	}
}

func TestOwnSTTSlowAndWrong(t *testing.T) {
	shortTalk(t)
	f := &fakeSTT{said: []string{"no I said maybe"}, delay: 600 * time.Millisecond}
	srv := httptest.NewServer(f)
	defer srv.Close()
	p, s := runSttPhase(t, SttTarget{Provider: "own", URL: srv.URL, Steps: []int{1}}, testOpts(), "yes that is right")
	if s.Status != "failed" || s.Slow != s.Turns || s.Good != 0 || len(s.Reasons) != 2 {
		t.Fatalf("%+v", s)
	}
	if !strings.Contains(s.Reasons[0], "within 400 ms") || !strings.Contains(s.Reasons[1], "heard wrong") {
		t.Errorf("reasons %q", s.Reasons)
	}
	if len(p.problems) != s.Turns || p.problems[0].Said != "yes that is right" || p.problems[0].Heard != "no I said maybe" {
		t.Errorf("turns to check %+v", p.problems)
	}
}

func TestOwnSTTMissingFinal(t *testing.T) {
	shortTalk(t)
	agentGapMinS, agentGapMaxS = 1.6, 1.7 // longer than the live app waits for a final, as on real calls
	f := &fakeSTT{said: []string{"x"}, noFinal: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	p, s := runSttPhase(t, SttTarget{Provider: "own", URL: srv.URL, Steps: []int{1}}, testOpts(), "partial")
	if s.Status != "failed" || s.Turns == 0 || s.Missing != s.Turns {
		t.Fatalf("%+v", s)
	}
	if p.problems[0].Heard != "partial" || *s.WordErrPct != 0 { // the live app would use the partial words
		t.Errorf("heard %q, errors %v", p.problems[0].Heard, *s.WordErrPct)
	}
}

func TestOwnSTTRefused(t *testing.T) {
	shortTalk(t)
	srv := httptest.NewServer(&fakeSTT{refuse: 503})
	defer srv.Close()
	_, s := runSttPhase(t, SttTarget{Provider: "own", URL: srv.URL, Steps: []int{2}}, testOpts(), "x")
	if s.Status != "failed" || s.CallsFailed == 0 || s.CallsFailed != s.Attempts {
		t.Fatalf("%+v", s)
	}
	if msg, _ := s.Errors[0][0].(string); msg != "Refused: HTTP 503 server_busy" {
		t.Errorf("error %q", msg)
	}
	sum := strings.Join(sttSummary(SttPhaseSnapshot{Name: "Own STT", Steps: []SttStepSnapshot{s}}, testOpts()), " ")
	if !strings.Contains(sum, "server_busy") {
		t.Errorf("summary: %s", sum)
	}
}

// fakeDeepgram answers with interim words while audio comes, and the final words on Finalize.
func fakeDeepgram(said string, finalized *atomic.Int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Header.Get("Authorization") != "Token dg-test" || q.Get("encoding") != "linear16" || q.Get("sample_rate") != "8000" {
			w.WriteHeader(401)
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx := r.Context()
		result := func(text string, final, fromFinalize bool) {
			b, _ := json.Marshal(map[string]any{"type": "Results", "is_final": final, "speech_final": false, "from_finalize": fromFinalize,
				"channel": map[string]any{"alternatives": []any{map[string]any{"transcript": text}}}})
			_ = ws.Write(ctx, websocket.MessageText, b)
		}
		loud := 0
		for {
			kind, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			if kind == websocket.MessageBinary {
				var peak float64
				for i := 0; i+1 < len(data); i += 2 {
					peak = max(peak, math.Abs(float64(int16(uint16(data[i])|uint16(data[i+1])<<8))))
				}
				if peak > 1000 {
					if loud++; loud == 3 {
						result("yes", false, false)
					}
				}
				continue
			}
			if strings.Contains(string(data), "Finalize") {
				finalized.Add(1)
				words := strings.Fields(said)
				result(strings.Join(words[:2], " "), true, false) // the words come in two pieces
				result(strings.Join(words[2:], " "), true, true)
				loud = 0
			}
		}
	}
}

func TestDeepgramSTTCalls(t *testing.T) {
	shortTalk(t)
	var finalized atomic.Int64
	srv := httptest.NewServer(fakeDeepgram("Yes, that's right.", &finalized))
	defer srv.Close()
	o := testOpts()
	o.FinalizeMs = 300
	p, err := newSttPhase(SttTarget{Provider: "deepgram", APIKey: "dg-test", Steps: []int{1}}, o)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.target, deepgramListenURL) || !strings.Contains(p.target, "endpointing=300") || strings.Contains(p.target, "dg-test") {
		t.Fatalf("target %s", p.target)
	}
	p.target = "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/listen?" + strings.SplitN(p.target, "?", 2)[1]
	p.setClips(testClips("yes that is right", 3))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p.run(ctx)
	s := p.snapshot().Steps[0]
	if s.Status != "passed" || s.Turns < 2 || s.Good != s.Turns || *s.WordErrPct != 0 || finalized.Load() < int64(s.Turns) {
		t.Fatalf("%+v (finalized %d)", s, finalized.Load())
	}
}

// ------------------------------------------------------------------- the whole run

func TestSttStartChecksTheRequest(t *testing.T) {
	a := &App{outputs: t.TempDir()}
	lines := make([]string, 12)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i)
	}
	o := SttOptions{MinCallS: 60, MaxCallS: 180, CommitMs: 300, FinalizeMs: 800, MaxReplyMs: 500, GoodPct: 99, MaxWerPct: 15, RampS: 30, HoldS: 300}
	for name, c := range map[string]struct {
		req  sttRequest
		want string
	}{
		"few lines":   {sttRequest{Options: o, Lines: lines[:3]}, "at least 10 caller lines"},
		"no voice":    {sttRequest{Options: o, Lines: lines}, "Pick who speaks"},
		"no address":  {sttRequest{Options: o, Lines: lines, Voice: CallerVoice{Provider: "chatterbox"}, Targets: []SttTarget{{Provider: "own", Steps: []int{1}}}}, "enter its address"},
		"no target":   {sttRequest{Options: o, Lines: lines, Voice: CallerVoice{Provider: "chatterbox"}}, "Tick at least one"},
		"bad options": {sttRequest{Options: SttOptions{}, Lines: lines}, "Call length"},
		"too many":    {sttRequest{Options: o, Lines: lines, Voice: CallerVoice{Provider: "chatterbox"}, Targets: []SttTarget{{Provider: "own", URL: "wss://x/y", Steps: []int{5000}}}}, "1-1000"},
	} {
		t.Setenv("STT_URL", "")
		body, _ := json.Marshal(c.req)
		w := httptest.NewRecorder()
		a.handleSttStart(w, httptest.NewRequest("POST", "/api/sttsim/start", strings.NewReader(string(body))))
		if w.Code != 400 || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}

func TestSttSimRunsAndReports(t *testing.T) {
	shortTalk(t)
	f := &fakeSTT{delay: 20 * time.Millisecond}
	stt := httptest.NewServer(f)
	defer stt.Close()
	// A Chatterbox stand-in that speaks every line as a short tone, in WAV.
	var made atomic.Int64
	tts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		made.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["response_format"] != "wav" || body["voice"] == "" {
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		quiet := make([]int16, 2400)
		pcm := append(append(append([]int16{}, quiet...), tone(300, 24000, 0.4, 6000)...), quiet...)
		_, _ = w.Write(pcmToWAV(pcmBytes(pcm), 24000))
	}))
	defer tts.Close()

	lines := make([]string, 10)
	for i := range lines {
		lines[i] = "zero"
		if i > 0 {
			lines[i] = fmt.Sprintf("zero %s", strings.Repeat("oh ", i)) // all different, all digits
		}
	}
	f.said = lines
	o := testOpts()
	voice := CallerVoice{Provider: "chatterbox", Config: ProviderConfig{URL: tts.URL, BodyTemplate: `{"input":"{{text}}","voice":"hannah"}`},
		Voices: []string{"sarah", "grant"}}
	dir := t.TempDir()
	for round := 1; round <= 2; round++ {
		p, err := newSttPhase(SttTarget{Provider: "own", URL: stt.URL, Steps: []int{1}}, o)
		if err != nil {
			t.Fatal(err)
		}
		f.next.Store(0) // one call, so its lines and the server's answers keep in step
		s := newSttSim([]*sttPhase{p}, o, voice, lines, dir)
		s.Run()
		snap := s.Snapshot()
		if snap.Running || snap.Report == nil || snap.Prep != nil || snap.TimeLeft != nil {
			t.Fatalf("round %d: %+v", round, snap)
		}
		ph := snap.Phases[0]
		if ph.Steps[0].Turns == 0 || len(ph.Summary) == 0 || !strings.Contains(ph.Summary[0], "kept up with every step") {
			t.Errorf("round %d: %+v %q", round, ph.Steps[0], ph.Summary)
		}
	}
	if made.Load() != 10 {
		t.Errorf("the voice was asked for %d lines; the second run should reuse the 10 it made", made.Load())
	}
}

func TestSttPrepFailure(t *testing.T) {
	tts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("ID3\x03\x00\x00\x00\x00\x00\x00 mp3 data"))
	}))
	defer tts.Close()
	p, _ := newSttPhase(SttTarget{Provider: "own", URL: "ws://127.0.0.1:1/x", Steps: []int{1}}, testOpts())
	lines := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	s := newSttSim([]*sttPhase{p}, testOpts(), CallerVoice{Provider: "chatterbox", Config: ProviderConfig{URL: tts.URL}}, lines, t.TempDir())
	s.Run()
	snap := s.Snapshot()
	if snap.Prep == nil || !strings.Contains(snap.Prep.Error, "needs WAV") || snap.Phases[0].Steps[0].Status != "skipped" {
		t.Errorf("%+v %+v", snap.Prep, snap.Phases[0].Steps)
	}
}

func TestSttConnectionTest(t *testing.T) {
	srv := httptest.NewServer(&fakeSTT{wantKey: "Bearer good"})
	defer srv.Close()
	check := func(key string) map[string]any {
		body, _ := json.Marshal(SttTarget{URL: srv.URL, APIKey: key, Model: "nemotron-en", Rate: 16000})
		rec := httptest.NewRecorder()
		(&App{}).handleSttTest(rec, httptest.NewRequest("POST", "/api/stt/test", bytes.NewReader(body)))
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	if out := check("good"); out["ok"] != true {
		t.Errorf("good key: %v", out)
	}
	if out := check("bad"); out["ok"] != false || !strings.Contains(out["error"].(string), "HTTP 401") {
		t.Errorf("bad key: %v", out)
	}
}
