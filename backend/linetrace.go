package main

import (
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// maxTracedLines limits how many problem lines each load step keeps.
const maxTracedLines = 500

// LineTrace is the timeline of one spoken line, so the TTS team can find it in their logs and see
// whether a delay happened inside their server or outside it. All times are UTC.
type LineTrace struct {
	Calls         int      `json:"calls"` // simultaneous calls in this step
	Voice         string   `json:"voice"`
	Session       string   `json:"session"`
	Call          int64    `json:"call"`
	Line          int      `json:"line"` // position within the call, from 1
	Result        string   `json:"result"`
	Chars         int      `json:"chars"`         // exactly what was sent, tags included
	SpokenChars   int      `json:"spokenChars"`   // without tags
	FirstSentence int      `json:"firstSentence"` // characters in the first sentence, without tags
	TextSentAt    string   `json:"textSentAt"`    // just before the text was sent
	FlushSentAt   string   `json:"flushSentAt"`   // once the flush had been sent
	FirstAudioAt  string   `json:"firstAudioAt"`
	FlushedAt     string   `json:"flushedAt"`
	WaitMs        *int64   `json:"waitMs"`           // text sent -> first audio
	NoNetMs       *int64   `json:"withoutNetworkMs"` // waitMs - pingMs: what the line is judged on
	AfterFlushMs  *int64   `json:"afterFlushMs"`     // flush sent -> first audio
	ServerMs      *int64   `json:"serverMs"`     // the server's own ttfa_ms
	OutsideMs     *int64   `json:"outsideMs"`    // waitMs - serverMs
	PingMs        *float64 `json:"pingMs"`       // latest network round trip on this connection
	Cached        bool     `json:"cached"`
	Gaps          int      `json:"gaps"`
	GapMs         int64    `json:"gapMs"`
	GapsBetween   int      `json:"gapsBetween"` // gaps after the server finished a part of the line (segment_done)
	Move          string   `json:"move"` // why the live app would have moved the call to Deepgram
	Error         string   `json:"error"`
	Text          string   `json:"text"`
}

var (
	anyTag      = regexp.MustCompile(`\[\[[^\]]*\]\]|<break\b[^>]*>|\[[^\]]*\]`)
	sentenceEnd = regexp.MustCompile(`[.!?](\s|$)`)
)

func spokenText(text string) string {
	return strings.Join(strings.Fields(anyTag.ReplaceAllString(text, " ")), " ")
}

func firstSentence(spoken string) string {
	if end := sentenceEnd.FindStringIndex(spoken); end != nil {
		return strings.TrimSpace(spoken[:end[1]])
	}
	return spoken
}

func utc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func newLineTrace(r lineResult, session string, call int64, line int, text string, o SimOptions) LineTrace {
	spoken := spokenText(text)
	t := LineTrace{
		Session: session, Call: call, Line: line, Text: text,
		Chars: utf8.RuneCountInString(text), SpokenChars: utf8.RuneCountInString(spoken),
		FirstSentence: utf8.RuneCountInString(firstSentence(spoken)),
		TextSentAt:    utc(r.textAt), FlushSentAt: utc(r.flushAt), FirstAudioAt: utc(r.audioAt), FlushedAt: utc(r.doneAt),
		Cached: r.cached, Gaps: r.gaps, GapMs: r.gapTotal.Milliseconds(), GapsBetween: r.gapsBetween, Move: r.move, Error: r.problem(),
	}
	if r.serverFirst >= 0 {
		t.ServerMs = &r.serverFirst
	}
	if r.started {
		wait, noNet, after := r.first.Milliseconds(), r.wait().Milliseconds(), r.audioAt.Sub(r.flushAt).Milliseconds()
		t.WaitMs, t.NoNetMs, t.AfterFlushMs = &wait, &noNet, &after
		if t.ServerMs != nil {
			outside := wait - *t.ServerMs
			t.OutsideMs = &outside
		}
	}
	if r.pingUs > 0 {
		t.PingMs = round1(float64(r.pingUs) / 1000)
	}
	t.Result = r.result(o)
	return t
}

// problem says why the line failed: it broke off, or part of its speech is missing.
func (r lineResult) problem() string { return firstNonEmpty(r.err, r.incomplete) }

func (r lineResult) result(o SimOptions) string {
	switch {
	case r.problem() != "":
		return "failed"
	case r.late(o):
		return "late"
	case r.gaps > 0:
		return "gaps"
	}
	return "ok"
}

// network is the latest round trip on this line's connection: the text going out and the audio coming
// back. It depends on where this PC is, not on the TTS.
func (r lineResult) network() time.Duration { return time.Duration(r.pingUs) * time.Microsecond }

// wait is the time to first audio without the network to this PC. Lines are judged on it.
func (r lineResult) wait() time.Duration { return max(r.first-r.network(), 0) }

func limitOf(o SimOptions) time.Duration { return time.Duration(o.MaxWaitMs * float64(time.Millisecond)) }

// late says whether first audio took longer than callers should have to wait, leaving out the network.
func (r lineResult) late(o SimOptions) bool { return r.wait() > limitOf(o) }

// lateFromHere says whether the line was late only because of the network to this PC.
func (r lineResult) lateFromHere(o SimOptions) bool { return !r.late(o) && r.first > limitOf(o) }

// addTrace keeps every line of a one-call check, but only problem lines of a load step.
func (s *simStep) addTrace(t LineTrace, keepAll bool) {
	if keepAll || t.Result != "ok" && len(s.trace) < maxTracedLines {
		t.Calls = s.calls
		s.trace = append(s.trace, t)
	}
}

func (s *CallSim) lineLog() []LineTrace {
	out := []LineTrace{}
	for _, p := range s.phases {
		p.mu.Lock()
		for _, step := range p.steps {
			out = append(out, step.trace...)
		}
		p.mu.Unlock()
	}
	return out
}

// handleSimLines is separate from the status, which is polled every second and must stay small.
func (a *App) handleSimLines(w http.ResponseWriter, r *http.Request) {
	lines := []LineTrace{}
	if s := a.currentSim(); s != nil {
		lines = s.lineLog()
	}
	writeJSON(w, 200, map[string]any{"lines": lines})
}
