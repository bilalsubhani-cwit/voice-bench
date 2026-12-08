package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// One simulated call's connection to a speech-to-text server, speaking either our own STT's protocol
// (OpenAI Realtime transcription, as voice/stt_realtime.py in the live app) or Deepgram's /v1/listen.

const (
	sttConnectTimeout = 10 * time.Second // the live app's CONNECT_TIMEOUT_S
	sttWriteTimeout   = 5 * time.Second
	deepgramListenURL = "wss://api.deepgram.com/v1/listen"
)

type sttEvent struct {
	kind string // partial, final, error, closed
	text string // partial: all heard so far in this sentence; final: the words
	done bool   // final: the sentence is over (Deepgram can send a sentence in pieces)
	at   time.Time
}

type sttConn struct {
	ws       *websocket.Conn
	deepgram bool
	events   chan sttEvent
	sent     func(n int) // bytes of audio sent
	// forget: a sentence's final never came, so its partial words are dropped (as the live app does at
	// MISSING_FINAL_MS), and the next sentence's partial words start afresh.
	forget atomic.Bool
}

// sttDialError is a call that couldn't be opened. retryAfter is the server's Retry-After, if it sent one.
type sttDialError struct {
	msg        string
	retryAfter time.Duration
}

func (e *sttDialError) Error() string { return e.msg }

// ownSocketURL is the address as the live app opens it: ws(s), with intent=transcription and the model
// on the query (the gateway routes on it; OpenAI's own host rejects the model there).
func ownSocketURL(raw, model string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", errors.New("the STT address is not a valid URL")
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "ws", "wss":
	default:
		return "", errors.New("the STT address must start with wss://, ws://, https:// or http://")
	}
	q := u.Query()
	if q.Get("intent") == "" {
		q.Set("intent", "transcription")
	}
	if strings.ToLower(u.Hostname()) != "api.openai.com" && q.Get("model") == "" && model != "" {
		q.Set("model", model)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func deepgramListen(model string, rate int, endpointingMs int) string {
	q := url.Values{}
	for k, v := range map[string]string{
		"model": firstNonEmpty(model, "nova-3"), "encoding": "linear16", "sample_rate": strconv.Itoa(rate), "channels": "1",
		"language": "en", "interim_results": "true", "punctuate": "true", "smart_format": "true", "numerals": "true",
		"no_delay": "true", "endpointing": strconv.Itoa(endpointingMs),
	} {
		q.Set(k, v)
	}
	return deepgramListenURL + "?" + q.Encode()
}

// sessionUpdate is the first message on our own STT, as session_update() in the live app: no
// turn_detection, because our side decides when a sentence is over.
func sessionUpdate(model string, rate int, language string) []byte {
	transcription := map[string]any{"model": model}
	if language != "" {
		transcription["language"] = language
	}
	b, _ := json.Marshal(map[string]any{"type": "session.update", "session": map[string]any{
		"type": "transcription",
		"audio": map[string]any{"input": map[string]any{
			"format": map[string]any{"type": "audio/pcm", "rate": rate}, "transcription": transcription}},
	}})
	return b
}

func dialSTT(ctx context.Context, target string, header http.Header, insecure, deepgram bool) (*sttConn, error) {
	client := clientVerified
	if insecure {
		client = clientInsecure
	}
	dctx, cancel := context.WithTimeout(ctx, sttConnectTimeout)
	defer cancel()
	ws, resp, err := websocket.Dial(dctx, target, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil {
		de := &sttDialError{msg: "Could not connect: " + plainNetError(err)}
		if dctx.Err() != nil && ctx.Err() == nil {
			de.msg = fmt.Sprintf("No answer within %g s", sttConnectTimeout.Seconds())
		}
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			var body []byte
			if resp.Body != nil {
				body, _ = io.ReadAll(io.LimitReader(resp.Body, 2048))
			}
			de.msg = fmt.Sprintf("Refused: HTTP %d %s", resp.StatusCode, firstNonEmpty(errorCode(body), http.StatusText(resp.StatusCode)))
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
				de.retryAfter = time.Duration(s) * time.Second
			}
		}
		return nil, de
	}
	ws.SetReadLimit(1 << 20)
	c := &sttConn{ws: ws, deepgram: deepgram, events: make(chan sttEvent, 512), sent: func(int) {}}
	go c.readLoop(ctx)
	return c, nil
}

func plainNetError(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 && len(msg)-i < 80 {
		msg = msg[i+2:]
	}
	return msg
}

// errorCode finds the code in an error answer such as {"error": {"code": "server_busy"}}, so errors group
// by kind. The message itself is left out: it may quote what the server heard.
func errorCode(body []byte) string {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return strings.TrimSpace(preview(body))
	}
	if e, ok := m["error"].(map[string]any); ok {
		m = e
	} else if s, ok := m["error"].(string); ok {
		return s
	}
	for _, k := range []string{"code", "type", "message"} {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func (c *sttConn) write(ctx context.Context, kind websocket.MessageType, b []byte) error {
	wctx, cancel := context.WithTimeout(ctx, sttWriteTimeout)
	defer cancel()
	return c.ws.Write(wctx, kind, b)
}

func (c *sttConn) start(ctx context.Context, model string, rate int, language string) error {
	if c.deepgram {
		return nil
	}
	return c.write(ctx, websocket.MessageText, sessionUpdate(model, rate, language))
}

// send is one 50 ms piece of the caller's line.
func (c *sttConn) send(ctx context.Context, pcm []byte) error {
	var err error
	if c.deepgram {
		err = c.write(ctx, websocket.MessageBinary, pcm)
	} else {
		msg, _ := json.Marshal(map[string]string{"type": "input_audio_buffer.append", "audio": base64.StdEncoding.EncodeToString(pcm)})
		err = c.write(ctx, websocket.MessageText, msg)
		if err == nil {
			c.sent(len(msg))
			return nil
		}
	}
	if err == nil {
		c.sent(len(pcm))
	}
	return err
}

// endTurn asks for the final words: a commit on our own STT, Finalize on Deepgram.
func (c *sttConn) endTurn(ctx context.Context) error {
	msg := `{"type":"input_audio_buffer.commit"}`
	if c.deepgram {
		msg = `{"type":"Finalize"}`
	}
	return c.write(ctx, websocket.MessageText, []byte(msg))
}

func (c *sttConn) close() {
	if c.deepgram {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = c.ws.Write(ctx, websocket.MessageText, []byte(`{"type":"CloseStream"}`))
		cancel()
	}
	_ = c.ws.Close(websocket.StatusNormalClosure, "call over")
}

func (c *sttConn) emit(ctx context.Context, e sttEvent) bool {
	select {
	case c.events <- e:
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *sttConn) readLoop(ctx context.Context) {
	defer close(c.events)
	var partial string // own STT: the deltas of the sentence so far
	var pieces []string
	for {
		_, data, err := c.ws.Read(ctx)
		if err != nil {
			c.emit(ctx, sttEvent{kind: "closed", text: closeText(err), at: time.Now()})
			return
		}
		now := time.Now()
		var ev map[string]any
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		kind, _ := ev["type"].(string)
		if c.forget.Swap(false) {
			partial, pieces = "", nil
		}
		if c.deepgram {
			switch kind {
			case "Results":
				text := deepgramText(ev)
				final, _ := ev["is_final"].(bool)
				speechFinal, _ := ev["speech_final"].(bool)
				fromFinalize, _ := ev["from_finalize"].(bool)
				if !final {
					if text != "" {
						c.emit(ctx, sttEvent{kind: "partial", text: strings.Join(append(pieces, text), " "), at: now})
					}
					continue
				}
				if text != "" {
					pieces = append(pieces, text)
				}
				c.emit(ctx, sttEvent{kind: "final", text: text, done: speechFinal || fromFinalize, at: now})
				if speechFinal || fromFinalize {
					pieces = nil
				}
			case "Error":
				c.emit(ctx, sttEvent{kind: "error", text: "Deepgram error: " + firstNonEmpty(str(ev["err_code"]), str(ev["description"]), "unknown"), at: now})
			}
			continue
		}
		switch kind {
		case "conversation.item.input_audio_transcription.delta":
			if d, _ := ev["delta"].(string); d != "" {
				partial += d
				c.emit(ctx, sttEvent{kind: "partial", text: partial, at: now})
			}
		case "conversation.item.input_audio_transcription.completed":
			text, _ := ev["transcript"].(string)
			partial = ""
			c.emit(ctx, sttEvent{kind: "final", text: strings.TrimSpace(text), done: true, at: now})
		case "error":
			e, _ := ev["error"].(map[string]any)
			typ, code, msg := str(e["type"]), str(e["code"]), strings.ToLower(str(e["message"]))
			if emptyCommit(code + " " + msg) {
				c.emit(ctx, sttEvent{kind: "empty", at: now})
				continue
			}
			c.emit(ctx, sttEvent{kind: "error", text: fmt.Sprintf("Server error: %s, %s", firstNonEmpty(typ, "error"), firstNonEmpty(code, "no code")), at: now})
		}
	}
}

// emptyCommit: the server only says a commit found nothing to send (the live app ignores these).
func emptyCommit(text string) bool {
	text = strings.ToLower(text)
	for _, w := range []string{"commit_empty", "buffer_too_small", "buffer is empty", "too small", "no audio"} {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

func deepgramText(ev map[string]any) string {
	ch, _ := ev["channel"].(map[string]any)
	alts, _ := ch["alternatives"].([]any)
	if len(alts) == 0 {
		return ""
	}
	a, _ := alts[0].(map[string]any)
	return strings.TrimSpace(str(a["transcript"]))
}

func str(v any) string { s, _ := v.(string); return s }

func closeText(err error) string {
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		return strings.TrimSpace(fmt.Sprintf("The server closed the call (%d %s)", int(ce.Code), ce.Reason))
	}
	if errors.Is(err, context.Canceled) {
		return "stopped"
	}
	return "The connection was lost: " + plainNetError(err)
}

// handleSttTest checks our own STT from the Providers page: it opens one session as a call would, sends
// the session.update, and waits a moment for the server to object. No audio is sent.
func (a *App) handleSttTest(w http.ResponseWriter, r *http.Request) {
	var t SttTarget
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&t); err != nil {
		writeJSON(w, 400, map[string]any{"error": "Request body must be JSON"})
		return
	}
	t.Provider, t.Steps = "own", []int{1}
	p, err := newSttPhase(t, SttOptions{})
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": strings.TrimPrefix(err.Error(), "Own STT: ")})
		return
	}
	header := http.Header{}
	for k, v := range p.header {
		header.Set(k, v)
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	began := time.Now()
	c, err := dialSTT(ctx, p.target, header, p.t.Insecure, false)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "HTTP 401") || strings.Contains(msg, "HTTP 403") {
			msg += ". Check the API key."
		}
		writeJSON(w, 200, map[string]any{"ok": false, "error": msg})
		return
	}
	defer c.close()
	ms := time.Since(began).Milliseconds()
	if err := c.start(ctx, p.t.Model, p.rate, "en"); err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "Connected, but could not send the session settings: " + plainNetError(err)})
		return
	}
	wait := time.NewTimer(time.Second)
	defer wait.Stop()
	for {
		select {
		case e, open := <-c.events:
			if !open || e.kind == "closed" {
				writeJSON(w, 200, map[string]any{"ok": false, "error": "The server closed the session: " + firstNonEmpty(e.text, "no reason given")})
				return
			}
			if e.kind == "error" {
				writeJSON(w, 200, map[string]any{"ok": false, "error": e.text + ". Check the model name."})
				return
			}
		case <-wait.C:
			writeJSON(w, 200, map[string]any{"ok": true, "ms": ms, "model": p.t.Model})
			return
		}
	}
}
