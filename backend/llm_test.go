package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeLLM is an OpenAI-compatible chat server. It streams answer in pieces after delay.
type fakeLLM struct {
	answer      []string // the pieces of every answer
	endAfter    int      // with more messages than this, the answer ends the call
	delay       time.Duration
	wantKey     string
	noOptions   bool // refuse stream_options, as some servers do
	noTemp      bool // refuse temperature, as Claude's OpenAI-compatible endpoint does
	noUsage     bool
	status      int // answer every request with this HTTP status
	requests    atomic.Int64
	withOptions atomic.Int64
	mu          sync.Mutex
	lastBody    map[string]any
}

func (f *fakeLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/models" {
		_, _ = io.WriteString(w, `{"data":[{"id":"fake-model"},{"id":"other"}]}`)
		return
	}
	if r.URL.Path != "/v1/chat/completions" {
		w.WriteHeader(404)
		return
	}
	if r.Header.Get("Authorization") != f.wantKey {
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"error":{"message":"bad key","code":"invalid_api_key"}}`)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.lastBody = body
	f.mu.Unlock()
	if _, ok := body["stream_options"]; ok {
		f.withOptions.Add(1)
		if f.noOptions {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"message":"Unknown field stream_options"}}`)
			return
		}
	}
	if _, ok := body["temperature"]; ok && f.noTemp {
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"temperature is not supported for this model."}}`)
		return
	}
	f.requests.Add(1)
	if f.status != 0 {
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, `{"error":{"code":"overloaded"}}`)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	fl := w.(http.Flusher)
	send := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", b)
		fl.Flush()
	}
	time.Sleep(f.delay)
	pieces := f.answer
	msgs, _ := body["messages"].([]any)
	if f.endAfter > 0 && len(msgs) > f.endAfter {
		pieces = append(pieces[:len(pieces):len(pieces)], " Bye. [END]")
	}
	for _, p := range pieces {
		send(map[string]any{"model": "fake-model", "choices": []any{map[string]any{"delta": map[string]any{"content": p}}}})
		time.Sleep(10 * time.Millisecond)
	}
	send(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "stop"}}})
	if !f.noUsage {
		send(map[string]any{"choices": []any{}, "usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 7}})
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func serveLLM(t *testing.T, f *fakeLLM) LLMTarget {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return LLMTarget{Name: "Fake", URL: srv.URL + "/v1", APIKey: "sk-llm", Model: "fake-model"}
}

func TestChatURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://llm.example.com/v1":               "https://llm.example.com/v1/chat/completions",
		"https://llm.example.com/v1/":              "https://llm.example.com/v1/chat/completions",
		"https://llm.example.com":                  "https://llm.example.com/v1/chat/completions",
		"http://10.0.0.5:8000/v1/chat/completions": "http://10.0.0.5:8000/v1/chat/completions",
		"https://gw.example.com/openai/v1?x=1":     "https://gw.example.com/openai/v1/chat/completions",
		"https://llm.example.com/v1/models":        "https://llm.example.com/v1/chat/completions",
	} {
		if got, err := chatURL(in); err != nil || got != want {
			t.Errorf("%s: got %s %v, want %s", in, got, err, want)
		}
	}
	if _, err := chatURL("llm.example.com"); err == nil {
		t.Error("an address without http(s) was accepted")
	}
}

func TestAskLLMStreams(t *testing.T) {
	f := &fakeLLM{answer: []string{"Yes", ", that", " is", " right."}, delay: 80 * time.Millisecond, wantKey: "Bearer sk-llm"}
	target := serveLLM(t, f)
	r, err := askLLM(context.Background(), target, []chatMsg{{Role: "user", Content: "Hi"}}, 50, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if r.text != "Yes, that is right." || r.tokensIn != 12 || r.tokensOut != 7 || !r.counted || r.model != "fake-model" {
		t.Fatalf("%+v", r)
	}
	if r.firstMs < 70 || r.firstMs > 300 || r.totalMs < r.firstMs+10 {
		t.Errorf("first %d ms, total %d ms", r.firstMs, r.totalMs)
	}
	if f.lastBody["stream"] != true || f.lastBody["max_tokens"] != 50.0 || f.lastBody["model"] != "fake-model" {
		t.Errorf("request %v", f.lastBody)
	}
}

func TestAskLLMWithoutStreamOptions(t *testing.T) {
	f := &fakeLLM{answer: []string{"One", " two"}, wantKey: "", noOptions: true, noUsage: true}
	target := serveLLM(t, f)
	target.APIKey = ""
	for range 2 {
		r, err := askLLM(context.Background(), target, []chatMsg{{Role: "user", Content: "Hi"}}, 50, 0.5)
		if err != nil {
			t.Fatal(err)
		}
		if r.text != "One two" || r.counted || r.tokensOut != 2 {
			t.Fatalf("%+v", r)
		}
	}
	if n := f.withOptions.Load(); n != 1 {
		t.Errorf("stream_options sent %d times; the second request should leave it out", n)
	}
}

func TestAskLLMWithoutTemperature(t *testing.T) {
	f := &fakeLLM{answer: []string{"Hi"}, wantKey: "Bearer sk-llm", noOptions: true, noTemp: true}
	target := serveLLM(t, f)
	for range 2 {
		r, err := askLLM(context.Background(), target, []chatMsg{{Role: "user", Content: "Hi"}}, 50, 0.5)
		if err != nil {
			t.Fatal(err)
		}
		if r.text != "Hi" {
			t.Fatalf("%+v", r)
		}
	}
	if _, ok := f.lastBody["temperature"]; ok {
		t.Error("temperature still sent after the server refused it")
	}
	if n := f.requests.Load(); n != 2 {
		t.Errorf("%d answered requests, want 2", n)
	}
}

func TestHTTPAdviceShowsTheMessage(t *testing.T) {
	got := httpAdvice(400, []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"model: not found"}}`))
	if got != "HTTP 400 invalid_request_error: model: not found" {
		t.Errorf("%q", got)
	}
}

func TestAskLLMErrors(t *testing.T) {
	target := serveLLM(t, &fakeLLM{wantKey: "Bearer right"})
	_, err := askLLM(context.Background(), target, []chatMsg{{Role: "user", Content: "Hi"}}, 50, 0.5)
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || !strings.Contains(err.Error(), "Check the API key") {
		t.Errorf("wrong key: %v", err)
	}
	target = serveLLM(t, &fakeLLM{wantKey: "Bearer sk-llm", status: 503})
	if _, err = askLLM(context.Background(), target, nil, 50, 0.5); err == nil || !strings.Contains(err.Error(), "HTTP 503 overloaded") {
		t.Errorf("busy: %v", err)
	}
	target.URL = "http://127.0.0.1:1/v1"
	if _, err = askLLM(context.Background(), target, nil, 50, 0.5); err == nil || !strings.Contains(err.Error(), "Could not connect") {
		t.Errorf("no server: %v", err)
	}
}

func TestLLMConnectionTest(t *testing.T) {
	target := serveLLM(t, &fakeLLM{answer: []string{"Hello there, nice to meet."}, wantKey: "Bearer sk-llm"})
	target.Model = ""
	a := &App{}
	body, _ := json.Marshal(target)
	rec := httptest.NewRecorder()
	a.handleLLMTest(rec, httptest.NewRequest("POST", "/api/llm/test", strings.NewReader(string(body))))
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["ok"] != true || got["model"] != "fake-model" || !strings.Contains(fmt.Sprint(got["models"]), "other") {
		t.Fatalf("%v", got)
	}
	target.APIKey = "wrong"
	body, _ = json.Marshal(target)
	rec = httptest.NewRecorder()
	a.handleLLMTest(rec, httptest.NewRequest("POST", "/api/llm/test", strings.NewReader(string(body))))
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["ok"] != false || !strings.Contains(fmt.Sprint(got["error"]), "Check the API key") {
		t.Fatalf("%v", got)
	}
}

func TestCleanLine(t *testing.T) {
	for in, want := range map[string]string{
		"Agent: Hi there!":                               "Hi there!",
		"*smiles* Sure, Thursday works. [END]":           "Sure, Thursday works.",
		"<think>They asked about time.</think> At 3 pm.": "At 3 pm.",
		`"Okay, bye!"`:                                   "Okay, bye!",
		"<think>still thinking":                          "",
	} {
		got, _ := cleanLine(in)
		if got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	if _, ended := cleanLine("Bye now [end]"); !ended {
		t.Error("[end] not seen")
	}
}

func TestLLMLoadRuns(t *testing.T) {
	f := &fakeLLM{answer: []string{"Paris", " is", " the", " capital."}, delay: 30 * time.Millisecond, wantKey: "Bearer sk-llm"}
	target := serveLLM(t, f)
	dir := t.TempDir()
	req := llmLoadRequest{LLM: target, Prompts: []string{"a?", "b?", "c?", "d?", "e?"}, Steps: []int{3, 1},
		Options: LLMLoadOptions{MaxTokens: 100, MaxFirstMs: 1000, GoodPct: 95, System: "Be brief.", RampS: 0, HoldS: 30}}
	tgt, prompts, steps, err := req.build()
	if err != nil {
		t.Fatal(err)
	}
	x := newLLMLoad(tgt, req.Options, prompts, steps, dir)
	x.l.holdS = 1.5
	done := make(chan struct{})
	go func() { x.Run(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the run never finished")
	}
	snap := x.Snapshot()
	if snap.Passed != 3 || snap.FailedAt != 0 || len(snap.Steps) != 2 {
		t.Fatalf("%+v", snap)
	}
	for _, s := range snap.Steps {
		if s.Requests < 5 || s.Good != s.Requests || s.FirstMs["p50"] < 25 || s.TokensPerS == nil || *s.TokensPerS <= 0 || s.SpeedP50 == nil {
			t.Errorf("%+v", s)
		}
	}
	if snap.Steps[1].OpenAvg < 2 {
		t.Errorf("3 people asking, but %v at once on average", snap.Steps[1].OpenAvg)
	}
	if sys := f.lastBody["messages"].([]any)[0].(map[string]any); sys["role"] != "system" || sys["content"] != "Be brief." {
		t.Errorf("system prompt %v", sys)
	}
	if len(snap.Summary) < 3 || !strings.Contains(snap.Summary[0], "up to 3 people") {
		t.Errorf("%q", snap.Summary)
	}
	if snap.Report == nil {
		t.Fatal("no report")
	}
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(*snap.Report)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "sk-llm") || !strings.Contains(string(data), `"answer": "Paris is the capital."`) {
		t.Error("the report has a key, or no answers")
	}
	a := &App{llm: x}
	rec := httptest.NewRecorder()
	a.handleLLMCSV(rec, httptest.NewRequest("GET", "/api/llmload/requests.csv", nil))
	if lines := strings.Count(rec.Body.String(), "\n"); lines != snap.Requests+1 {
		t.Errorf("CSV has %d lines for %d requests", lines, snap.Requests)
	}
}

func TestLLMLoadFailsWhenSlow(t *testing.T) {
	target := serveLLM(t, &fakeLLM{answer: []string{"Late."}, delay: 300 * time.Millisecond, wantKey: "Bearer sk-llm"})
	x := newLLMLoad(target, LLMLoadOptions{MaxTokens: 50, MaxFirstMs: 100, GoodPct: 95, StopOnFail: true}, []string{"q"}, []int{1, 2}, t.TempDir())
	x.l.holdS = 1
	x.Run()
	snap := x.Snapshot()
	if snap.FailedAt != 1 || snap.Steps[1].Status != "skipped" || !strings.Contains(snap.Steps[0].Reasons[0], "started within 100 ms") {
		t.Fatalf("%+v", snap)
	}
	if worst := x.worst(10); len(worst) == 0 || worst[0].Result != "slow" {
		t.Errorf("%+v", worst)
	}
}

// ttsTone is a voice that says every line as a short tone, as WAV.
func ttsTone(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(40 * time.Millisecond)
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(pcmToWAV(pcmBytes(tone(300, 24000, 0.5, 6000)), 24000))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1/audio/speech"
}

func runConvo(t *testing.T, llm *fakeLLM, stt *fakeSTT, maxLines int) *ConvoSim {
	t.Helper()
	target := serveLLM(t, llm)
	sttSrv := httptest.NewServer(stt)
	t.Cleanup(sttSrv.Close)
	req := convoRequest{
		Options: ConvoOptions{MaxLines: maxLines, MaxTokens: 60, MaxWaitMs: 1500, GoodPct: 90, MaxWerPct: 15, CommitMs: 300, HoldS: 30},
		Agent:   ConvoSide{LLM: target, Script: "You remind people of appointments.", Voice: "sarah"},
		Caller:  ConvoSide{LLM: target, Script: "You answer the phone.", Voice: "grant"},
		Stt:     SttTarget{URL: sttSrv.URL, APIKey: "sk-test", Model: "nemotron-en", Rate: 16000},
		Steps:   []int{2},
	}
	req.Voice.Provider = "chatterbox"
	req.Voice.Config = ProviderConfig{URL: ttsTone(t), BodyTemplate: `{"input": "{{text}}"}`}
	c, err := req.build(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c.l.holdS = 8
	done := make(chan struct{})
	go func() { c.Run(); close(done) }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		c.cancel()
		t.Fatal("the run never finished")
	}
	return c
}

func TestConvoCalls(t *testing.T) {
	llm := &fakeLLM{answer: []string{"Yes", " that", " is", " right."}, delay: 50 * time.Millisecond, wantKey: "Bearer sk-llm", endAfter: 4}
	stt := &fakeSTT{said: []string{"Yes, that is right."}, delay: 100 * time.Millisecond, wantKey: "Bearer sk-test"}
	c := runConvo(t, llm, stt, 10)
	snap := c.Snapshot()
	s := snap.Steps[0]
	if s.Status != "passed" || s.Turns < 4 || s.CallsFailed != 0 || s.Good < s.Turns-1 {
		t.Fatalf("%+v", s)
	}
	// Each wait: 300 ms before asking + 100 ms STT + about 80 ms LLM + 40 ms voice, give or take a 50 ms piece.
	if w := s.WaitMs["p50"]; w < 450 || w > 900 {
		t.Errorf("wait %d ms", w)
	}
	if s.SttMs["p50"] < 90 || s.LlmMs["p50"] < 50 || s.TtsMs["p50"] < 35 {
		t.Errorf("parts %v %v %v", s.SttMs, s.LlmMs, s.TtsMs)
	}
	if s.Goodbyes == 0 || s.Goodbyes != s.CallsEnded {
		t.Errorf("%d goodbyes in %d ended calls", s.Goodbyes, s.CallsEnded)
	}
	_, calls := c.lists()
	if len(calls) == 0 {
		t.Fatal("no calls kept")
	}
	call := calls[0]
	if call.Ending != "goodbye" || len(call.Lines) < 3 || call.Lines[0].Speaker != "agent" || call.Lines[1].Speaker != "caller" ||
		call.Lines[0].WaitMs != nil || call.Lines[1].WaitMs == nil || call.Lines[0].Heard == "" {
		t.Errorf("%+v", call)
	}
	// The caller's LLM got what the STT heard, not what the agent's LLM wrote.
	llm.mu.Lock()
	msgs := fmt.Sprint(llm.lastBody["messages"])
	llm.mu.Unlock()
	if !strings.Contains(msgs, "Yes, that is right.") {
		t.Errorf("heard words not passed on: %s", msgs)
	}
	if stt.open.Load() != 0 {
		t.Error("STT calls left open")
	}
	if !strings.Contains(strings.Join(snap.Summary, " "), "kept up together at every step") {
		t.Errorf("%q", snap.Summary)
	}
}

func TestConvoLLMFailure(t *testing.T) {
	llm := &fakeLLM{wantKey: "Bearer sk-llm", status: 500}
	stt := &fakeSTT{said: []string{"x"}, wantKey: "Bearer sk-test"}
	c := runConvo(t, llm, stt, 6)
	snap := c.Snapshot()
	s := snap.Steps[0]
	if s.Status != "failed" || s.Failed == 0 || len(s.Errors) == 0 || !strings.Contains(fmt.Sprint(s.Errors[0][0]), "LLM (agent): HTTP 500") {
		t.Fatalf("%+v", s)
	}
	if !strings.Contains(strings.Join(snap.Summary, " "), "server errors") {
		t.Errorf("%q", snap.Summary)
	}
}

func TestConvoAdviceNamesThePart(t *testing.T) {
	got := strings.Join(convoAdvice(map[string]int{"Speech-to-text: Refused: HTTP 401 invalid_api_key": 3}), " ")
	if strings.Contains(got, "LLM") || !strings.Contains(got, "Speech-to-text: the server refused the key") {
		t.Errorf("%q", got)
	}
	got = strings.Join(convoAdvice(map[string]int{"LLM (caller): HTTP 401 Unauthorized. Check the API key": 1}), " ")
	if !strings.Contains(got, "The LLM refused the key") || strings.Contains(got, "Speech-to-text") {
		t.Errorf("%q", got)
	}
}
