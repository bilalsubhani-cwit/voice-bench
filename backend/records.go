package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
	"time"
)

// What a step keeps for the analysis: a small record of every line (the line details keep only problem
// lines), every network ping, and the times this PC fell behind. All times are from the step's start.

const (
	pcCheckEvery = 20 * time.Millisecond
	pcPauseMin   = 100 * time.Millisecond // shorter pauses of this PC are normal
)

// Where a line comes in its call.
const (
	momentFirst    = "First line of a call"
	momentAfterCut = "Right after an interruption"
	momentOther    = "Other lines"
)

type lineRec struct {
	at, heard, end time.Duration // text sent, first audio (the end if there was none), line over
	call           int64
	voice          string
	first, server  int64 // ms to first audio, and the server's own figure; -1 if unknown
	net            int64 // ms of network round trip to this PC, 0 if unknown
	gap            int64 // ms of silence within the line
	chars          int   // without tags
	moment         string
	result         string // ok, late, gaps or failed
	cause          string // failed lines only
	move           string
}

// wait is the ms to first audio without the network to this PC, which lines are judged on; -1 if unknown.
func (r lineRec) wait() int64 {
	if r.first < 0 {
		return -1
	}
	return max(r.first-r.net, 0)
}

type pingRec struct {
	at   time.Duration
	ms   int64
	lost bool // no answer in time
}

// pcStall is a time when this PC was too busy to run the test on time.
type pcStall struct{ from, to time.Duration }

type records struct {
	recs    []lineRec
	pings   []pingRec
	stalls  []pcStall
	pcWorst time.Duration
	pcTicks int
}

func (s *simStep) since(t time.Time) time.Duration { return max(t.Sub(s.start), 0) }

func (s *simStep) addRecord(r lineResult, call int64, voice string, chars int, moment string, o SimOptions) {
	rec := lineRec{at: s.since(r.textAt), end: s.since(r.endAt), call: call, voice: voice, first: -1, server: r.serverFirst,
		gap: r.gapTotal.Milliseconds(), chars: chars, moment: moment, result: r.result(o), move: r.move}
	rec.heard = rec.end
	if r.started {
		rec.first, rec.heard = r.first.Milliseconds(), s.since(r.audioAt)
		rec.net = r.network().Milliseconds()
	}
	if msg := r.problem(); msg != "" {
		rec.cause = failureCause(msg)
	}
	s.recs = append(s.recs, rec)
}

func (p *SimPhase) addPing(at time.Time, took time.Duration, lost bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.watched; s != nil && !at.Before(s.start) {
		s.pings = append(s.pings, pingRec{s.since(at), (took.Microseconds() + 500) / 1000, lost})
	}
}

// watchPC keeps asking to be woken in a moment and notes how late that is. If this PC can't keep up,
// the audio looks late even when the server sent it on time.
func (p *SimPhase) watchPC(ctx context.Context) {
	for {
		due := time.Now().Add(pcCheckEvery)
		if !sleepCtx(ctx, pcCheckEvery) {
			return
		}
		now := time.Now()
		late := now.Sub(due)
		p.mu.Lock()
		if s := p.watched; s != nil && now.After(s.start) {
			s.pcTicks++
			s.pcWorst = max(s.pcWorst, late)
			if late >= pcPauseMin {
				s.stalls = append(s.stalls, pcStall{s.since(due), s.since(now)})
			}
		}
		p.mu.Unlock()
	}
}

// setupID changes when the server or the lines change. It is a hash, so a report doesn't give them away.
func setupID(target string, openers, lines []string) string {
	host := ""
	if u, err := url.Parse(target); err == nil {
		host = u.Host
	}
	sum := sha256.Sum256([]byte(host + "\n" + strings.Join(openers, "\n") + "\n\n" + strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:6])
}
