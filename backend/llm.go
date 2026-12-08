package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Talking to an LLM the way the live app does with a custom model: an OpenAI-compatible server
// ({address}/chat/completions), an optional key sent as "Authorization: Bearer", and a model name.
// Answers are streamed, so the first word can be timed.

const llmTimeout = 120 * time.Second

// LLMTarget is one LLM from the Providers page. Blank fields fall back to LLM_URL, LLM_API_KEY and
// LLM_MODEL in .env.
type LLMTarget struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	APIKey   string `json:"apiKey"`
	Model    string `json:"model"`
	Insecure bool   `json:"insecure"`
}

// resolve fills in .env values and checks the address.
func (t LLMTarget) resolve() (LLMTarget, error) {
	t.Name = firstNonEmpty(t.Name, "LLM")
	t.URL = firstNonEmpty(t.URL, env("LLM_URL"))
	t.APIKey = firstNonEmpty(t.APIKey, env("LLM_API_KEY"))
	t.Model = firstNonEmpty(t.Model, env("LLM_MODEL"))
	if t.URL == "" {
		return t, fmt.Errorf("%s: enter its address on the Providers page, such as https://<host>/v1", t.Name)
	}
	if _, err := chatURL(t.URL); err != nil {
		return t, fmt.Errorf("%s: %v", t.Name, err)
	}
	return t, nil
}

func (t LLMTarget) host() string {
	if u, err := url.Parse(t.URL); err == nil {
		return u.Host
	}
	return ""
}

// apiBase is the address up to /v1: what /chat/completions and /models hang off.
func apiBase(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("the address must start with http:// or https://, such as https://<host>/v1")
	}
	path := strings.TrimRight(u.Path, "/")
	path = strings.TrimSuffix(path, "/chat/completions")
	path = strings.TrimSuffix(path, "/models")
	if path == "" {
		path = "/v1"
	}
	u.Path, u.RawQuery, u.Fragment = path, "", ""
	return u.String(), nil
}

func chatURL(raw string) (string, error) {
	base, err := apiBase(raw)
	return base + "/chat/completions", err
}

type chatMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// llmReply is one answer and how long it took.
type llmReply struct {
	text      string
	firstMs   int64 // asking -> the first word of the answer (after any thinking)
	totalMs   int64 // asking -> the whole answer
	tokensIn  int
	tokensOut int
	counted   bool // tokensOut is the server's own count, not the pieces it was sent in
	cut       bool // stopped at the token limit
	thought   bool // the model thought before answering
	model     string
}

// tokPerS is how fast the answer was written once it started.
func (r llmReply) tokPerS() float64 {
	if s := float64(r.totalMs-r.firstMs) / 1000; s > 0.02 && r.tokensOut > 1 {
		return float64(r.tokensOut-1) / s
	}
	return 0
}

// llmError is a request that failed; msg is short and the same for the same kind of failure.
type llmError struct{ msg string }

func (e *llmError) Error() string { return e.msg }

// optionalFields are request fields some servers refuse. Claude's OpenAI-compatible
// endpoint, for one, refuses temperature on current models.
var optionalFields = []string{"stream_options", "temperature"}

// refused remembers, per address, the optional fields a server refused, so later requests leave them out.
// Each value is a map[string]bool that is never changed once stored.
var refused sync.Map

func refusedFields(target string) map[string]bool {
	if v, ok := refused.Load(target); ok {
		return v.(map[string]bool)
	}
	return nil
}

// refusedField names the optional field a 400 or 422 answer complains about, if any not already left out.
func refusedField(status int, body []byte, skip map[string]bool) string {
	if status != 400 && status != 422 {
		return ""
	}
	low := bytes.ToLower(body)
	for _, f := range optionalFields {
		if !skip[f] && bytes.Contains(low, []byte(f)) {
			return f
		}
	}
	return ""
}

func askLLM(ctx context.Context, t LLMTarget, msgs []chatMsg, maxTokens int, temperature float64) (llmReply, error) {
	target, err := chatURL(t.URL)
	if err != nil {
		return llmReply{}, &llmError{err.Error()}
	}
	skip := refusedFields(target)
	var (
		reply  llmReply
		status int
		body   []byte
	)
	for range len(optionalFields) + 1 {
		reply, status, body, err = postChat(ctx, t, target, msgs, maxTokens, temperature, skip)
		if err != nil {
			return reply, err
		}
		f := refusedField(status, body, skip)
		if f == "" {
			break
		}
		next := map[string]bool{f: true}
		for k := range skip {
			next[k] = true
		}
		skip = next
		refused.Store(target, skip)
	}
	if status >= 400 {
		return reply, &llmError{httpAdvice(status, body)}
	}
	return reply, nil
}

func httpAdvice(status int, body []byte) string {
	code := firstNonEmpty(errorCode(body), http.StatusText(status))
	msg := fmt.Sprintf("HTTP %d %s", status, code)
	if len(msg) > 140 {
		msg = msg[:140]
	}
	switch status {
	case 400, 422: // the code alone ("invalid_request_error") doesn't say what was wrong
		if m := errorMessage(body); m != "" && m != code {
			if len(m) > 200 {
				m = m[:200]
			}
			msg += ": " + m
		}
	case 401, 403:
		msg += ". Check the API key"
	case 404:
		msg += ". Check the address and the model name"
	}
	return msg
}

// errorMessage is the "message" of a JSON error answer, such as {"error":{"type":"…","message":"…"}}.
func errorMessage(body []byte) string {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	if e, ok := m["error"].(map[string]any); ok {
		m = e
	}
	s, _ := m["message"].(string)
	return strings.TrimSpace(s)
}

// postChat sends one request, without the optional fields in skip. A status of 400 or more comes back with its body and no error.
func postChat(ctx context.Context, t LLMTarget, target string, msgs []chatMsg, maxTokens int, temperature float64, skip map[string]bool) (llmReply, int, []byte, error) {
	req := map[string]any{"model": t.Model, "messages": msgs, "stream": true, "max_tokens": maxTokens}
	if !skip["temperature"] {
		req["temperature"] = temperature
	}
	if !skip["stream_options"] {
		req["stream_options"] = map[string]any{"include_usage": true}
	}
	payload, _ := json.Marshal(req)
	ctx, cancel := context.WithTimeout(ctx, llmTimeout)
	defer cancel()
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return llmReply{}, 0, nil, &llmError{"Bad address: " + err.Error()}
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "text/event-stream")
	hreq.Header.Set("User-Agent", "Voice Bench LLM test")
	if t.APIKey != "" {
		hreq.Header.Set("Authorization", "Bearer "+t.APIKey) // a header only, never the URL
	}
	client := clientVerified
	if t.Insecure {
		client = clientInsecure
	}
	start := time.Now()
	resp, err := client.Do(hreq)
	if err != nil {
		return llmReply{}, 0, nil, netFailure(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return llmReply{}, resp.StatusCode, body, nil
	}
	var r llmReply
	var text strings.Builder
	var pieces int
	add := func(content, reasoning string) {
		if reasoning != "" {
			r.thought = true
		}
		if content == "" {
			return
		}
		if r.firstMs == 0 && strings.TrimSpace(content) != "" {
			r.firstMs = time.Since(start).Milliseconds()
		}
		text.WriteString(content)
		pieces++
	}
	read := func(chunk map[string]any) error {
		if e, ok := chunk["error"]; ok && e != nil {
			b, _ := json.Marshal(map[string]any{"error": e})
			return &llmError{"The server sent an error: " + firstNonEmpty(errorCode(b), "unknown")}
		}
		if m := str(chunk["model"]); m != "" {
			r.model = m
		}
		if u, ok := chunk["usage"].(map[string]any); ok {
			if n, ok := u["prompt_tokens"].(float64); ok {
				r.tokensIn = int(n)
			}
			if n, ok := u["completion_tokens"].(float64); ok && n > 0 {
				r.tokensOut, r.counted = int(n), true
			}
		}
		choices, _ := chunk["choices"].([]any)
		for _, c := range choices {
			choice, _ := c.(map[string]any)
			if fr := str(choice["finish_reason"]); fr == "length" {
				r.cut = true
			}
			for _, key := range []string{"delta", "message"} {
				if d, ok := choice[key].(map[string]any); ok {
					add(str(d["content"]), firstNonEmpty(str(d["reasoning_content"]), str(d["reasoning"])))
				}
			}
		}
		return nil
	}

	ctype := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ctype, "application/json") { // the server ignored "stream" and sent it all at once
		var chunk map[string]any
		if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&chunk); err != nil {
			return r, 0, nil, &llmError{"The answer was not JSON"}
		}
		if err := read(chunk); err != nil {
			return r, 0, nil, err
		}
	} else {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			data, ok := strings.CutPrefix(line, "data:")
			if !ok {
				continue
			}
			data = strings.TrimSpace(data)
			if data == "[DONE]" {
				break
			}
			var chunk map[string]any
			if json.Unmarshal([]byte(data), &chunk) != nil {
				continue
			}
			if err := read(chunk); err != nil {
				return r, 0, nil, err
			}
		}
		if err := sc.Err(); err != nil {
			if ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return r, 0, nil, &llmError{fmt.Sprintf("No complete answer within %g s", llmTimeout.Seconds())}
			}
			if ctx.Err() != nil {
				return r, 0, nil, ctx.Err()
			}
			return r, 0, nil, &llmError{"The answer stopped halfway: " + plainNetError(err)}
		}
	}
	r.totalMs = time.Since(start).Milliseconds()
	r.text = strings.TrimSpace(text.String())
	if r.firstMs == 0 {
		r.firstMs = r.totalMs
	}
	if !r.counted {
		r.tokensOut = pieces
	}
	return r, resp.StatusCode, nil, nil
}

func netFailure(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &llmError{fmt.Sprintf("No answer within %g s", llmTimeout.Seconds())}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return &llmError{"Could not connect: " + plainNetError(err)}
}

// llmModels asks the server which models it has. Many self-hosted servers answer; some don't.
func llmModels(ctx context.Context, t LLMTarget) []string {
	base, err := apiBase(t.URL)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if t.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+t.APIKey)
	}
	client := clientVerified
	if t.Insecure {
		client = clientInsecure
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body) != nil {
		return nil
	}
	var out []string
	for _, m := range body.Data {
		if m.ID != "" {
			out = append(out, m.ID)
		}
	}
	return out
}

// handleLLMTest checks an LLM from the Providers page: it lists the models, then asks one short question.
func (a *App) handleLLMTest(w http.ResponseWriter, r *http.Request) {
	var t LLMTarget
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&t); err != nil {
		writeJSON(w, 400, map[string]any{"error": "Request body must be JSON"})
		return
	}
	t, err := t.resolve()
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": strings.TrimPrefix(err.Error(), t.Name+": ")})
		return
	}
	models := llmModels(r.Context(), t)
	if t.Model == "" {
		if len(models) == 0 {
			writeJSON(w, 200, map[string]any{"ok": false, "error": "Enter the model name: the server didn't list its models."})
			return
		}
		t.Model = models[0]
	}
	reply, err := askLLM(r.Context(), t, []chatMsg{{Role: "user", Content: "Say hello in five words."}}, 200, 0.2)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error(), "models": models})
		return
	}
	if reply.text == "" {
		msg := "Connected, but the answer was empty."
		if reply.thought {
			msg += " The model spent its tokens thinking."
		}
		writeJSON(w, 200, map[string]any{"ok": false, "error": msg, "models": models})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "ms": reply.firstMs, "totalMs": reply.totalMs, "model": firstNonEmpty(reply.model, t.Model),
		"answer": short(reply.text, 200), "models": models, "tokPerS": round1(reply.tokPerS())})
}
