package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runFull runs one full call phase against a fake voice and a fake speech-to-text.
func runFull(t *testing.T, tts *fakeTTS, stt *fakeSTT, steps []int, f FullOptions) (*SimPhase, SimPhaseSnapshot) {
	t.Helper()
	old := fullTurnRoom
	fullTurnRoom = time.Second
	t.Cleanup(func() { fullTurnRoom = old })
	srv := httptest.NewServer(stt)
	t.Cleanup(srv.Close)
	o := testOptions()
	o.MinCallS, o.MaxCallS, o.HoldS = 6, 7, 6
	p, err := newSimPhase("chatterbox", "sessions", ProviderConfig{URL: serve(t, tts)},
		[]string{"Hi, this is Aria."}, []string{"Line one.", "Line two."}, steps, o)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := newSttPhase(SttTarget{Provider: "own", URL: srv.URL, APIKey: "sk-test", Model: "nemotron-en", Steps: []int{1}},
		SttOptions{CommitMs: f.CommitMs, MaxReplyMs: f.SttMaxReplyMs})
	if err != nil {
		t.Fatal(err)
	}
	sp.setClips(testClips("yes that is right", 3))
	p.full = &fullSide{stt: sp, opts: f}
	for _, st := range p.steps {
		st.full = &fullStats{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	p.run(ctx)
	if ctx.Err() != nil {
		t.Fatal("the run never finished")
	}
	return p, p.snapshot()
}

func fullOpts() FullOptions {
	return FullOptions{MaxWaitMs: 1200, GoodPct: 90, MaxWerPct: 15, CommitMs: 300, SttMaxReplyMs: 500}
}

func TestFullCallTurns(t *testing.T) {
	tts := &fakeTTS{firstDelay: 80 * time.Millisecond, chunks: []int{4000}}
	stt := &fakeSTT{said: []string{"Yes, that's right."}, delay: 100 * time.Millisecond, wantKey: "Bearer sk-test"}
	f := fullOpts()
	f.ThinkingMs = 200
	_, ph := runFull(t, tts, stt, []int{2}, f)
	s := ph.Steps[0]
	if s.Status != "passed" || s.Full == nil || s.Full.Turns < 2 || s.Full.Good != s.Full.Turns {
		t.Fatalf("%+v %+v", s, s.Full)
	}
	// Caller wait = 300 ms before asking + 100 ms STT + 200 ms thinking + 80 ms voice, give or take a 50 ms piece.
	if w := s.Full.WaitMs["p50"]; w < 600 || w > 900 {
		t.Errorf("caller wait %d ms", w)
	}
	if r := s.Full.SttReplyMs["p50"]; r < 90 || r > 250 {
		t.Errorf("STT reply %d ms", r)
	}
	if *s.Full.WordErrPct != 0 {
		t.Errorf("words wrong %v", *s.Full.WordErrPct)
	}
	if s.Full.UploadMbps == nil || *s.Full.UploadMbps <= 0 {
		t.Error("no upload measured")
	}
	if stt.open.Load() != 0 {
		t.Error("STT calls left open")
	}
	sum := strings.Join(fullSummary(ph, f, 500), " ")
	if !strings.Contains(sum, "kept up together at every step, up to 2 calls") || !strings.Contains(sum, "plus 200 ms thinking time") {
		t.Errorf("summary: %s", sum)
	}
}

func TestFullCallSttRefused(t *testing.T) {
	tts := &fakeTTS{firstDelay: 50 * time.Millisecond, chunks: []int{4000}}
	_, ph := runFull(t, tts, &fakeSTT{refuse: 503}, []int{2}, fullOpts())
	s := ph.Steps[0]
	if s.Status != "failed" || s.CallsFailed == 0 {
		t.Fatalf("%+v", s)
	}
	if msg, _ := s.Errors[0][0].(string); !strings.HasPrefix(msg, "Speech-to-text: Refused: HTTP 503") {
		t.Errorf("error %q", msg)
	}
	if tts.open.Load() != 0 {
		t.Error("voice calls left open")
	}
	sum := strings.Join(fullSummary(ph, fullOpts(), 500), " ")
	if !strings.Contains(sum, "server_busy") {
		t.Errorf("summary: %s", sum)
	}
}

func TestFullCallNoFinal(t *testing.T) {
	shortTalk(t)
	tts := &fakeTTS{firstDelay: 50 * time.Millisecond, chunks: []int{4000}}
	stt := &fakeSTT{said: []string{"x"}, noFinal: true, wantKey: "Bearer sk-test"}
	_, ph := runFull(t, tts, stt, []int{1}, fullOpts())
	s := ph.Steps[0]
	if s.Full.Turns == 0 || s.Full.NoFinal != s.Full.Turns || s.Status != "failed" {
		t.Fatalf("%+v %+v", s, s.Full)
	}
	// The bot still answered every turn, after the live app's 1.5 s.
	if w := s.Full.WaitMs["p50"]; w < 1700 || w > 2200 { // 300 ms + 1.5 s + the voice
		t.Errorf("caller wait %d ms", w)
	}
}

func TestFullSimRunsAndReports(t *testing.T) {
	old := fullTurnRoom
	fullTurnRoom = time.Second
	t.Cleanup(func() { fullTurnRoom = old })
	tts := &fakeTTS{firstDelay: 50 * time.Millisecond, chunks: []int{4000}}
	ttsURL := serve(t, tts)
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { // speaks the caller lines
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(pcmToWAV(pcmBytes(tone(300, 24000, 0.4, 6000)), 24000))
	}))
	defer speech.Close()
	stt := httptest.NewServer(&fakeSTT{said: []string{"yes"}, delay: 50 * time.Millisecond, wantKey: "Bearer sk-test"})
	defer stt.Close()
	a := &App{outputs: t.TempDir()}
	lines := make([]string, 10)
	for i := range lines {
		lines[i] = "yes " + strings.Repeat("oh ", i) // all different
	}
	req := map[string]any{
		"sim": map[string]any{
			"options": map[string]any{"minCallS": 30, "maxCallS": 30, "talkPct": 70, "maxWaitMs": 500, "goodPct": 95, "rampS": 0, "holdS": 30, "stopOnFail": true},
			"phases": []map[string]any{{"provider": "chatterbox", "protocol": "sessions", "config": map[string]any{"url": ttsURL},
				"openers": []string{"Hi."}, "lines": []string{"One.", "Two."}, "steps": []int{1}}},
		},
		"full":  fullOpts(),
		"stt":   map[string]any{"url": stt.URL, "apiKey": "sk-test", "model": "nemotron-en", "rate": 16000},
		"voice": map[string]any{"provider": "chatterbox", "config": map[string]any{"url": speech.URL, "bodyTemplate": `{"input":"{{text}}","voice":"hannah"}`}, "voices": []string{"a"}},
		"lines": lines,
	}
	start := func() int {
		body, _ := json.Marshal(req)
		rec := httptest.NewRecorder()
		a.handleFullStart(rec, httptest.NewRequest("POST", "/api/fullcall/start", bytes.NewReader(body)))
		if rec.Code != 200 {
			t.Log(rec.Body.String())
		}
		return rec.Code
	}
	if code := start(); code != 200 {
		t.Fatalf("start: %d", code)
	}
	if code := start(); code != 409 {
		t.Errorf("a second start: %d", code)
	}
	time.Sleep(3 * time.Second) // stop while it measures: it must still finish
	a.full.cs.cancel()
	for deadline := time.Now().Add(20 * time.Second); a.full.Running(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the run never finished after Stop")
		}
	}
	snap := a.full.Snapshot()
	if snap.Report == nil || len(snap.Summary) == 0 || snap.Stt.Model != "nemotron-en" {
		t.Fatalf("%+v", snap)
	}
	data, err := os.ReadFile(filepath.Join(a.outputs, filepath.FromSlash(*snap.Report)))
	if err != nil || !strings.HasSuffix(*snap.Report, "_fullcall.json") || strings.Contains(string(data), "sk-test") {
		t.Fatalf("report %v %s", err, *snap.Report)
	}
}
