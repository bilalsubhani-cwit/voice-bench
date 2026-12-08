package main

import "time"

// What the live voice app (NextGen-DocumentRAG-BE, voice/tts_sessions.py) does when this TTS is slow.
// Its limits are provisional, so check them again when they change there.

const (
	liveWaitLimit   = 1200 * time.Millisecond // FIRST_AUDIO_SECONDS: to first audio, or the longest stall within a line
	liveCancelLimit = time.Second             // CLEARED_SECONDS: no "cleared" by then, and the connection is replaced
)

// Why the live app would have moved the rest of a call to Deepgram.
const (
	moveSlow   = "slow start"
	moveStall  = "stopped part-way"
	moveFailed = "failed"
)

// liveWatch applies the live app's limits to one line. Part-way through, the live app gives up only when
// nothing has arrived for liveWaitLimit and all the audio so far would have finished playing.
type liveWatch struct {
	first, last time.Time
	audio       time.Duration
	stalled     bool
}

func (w *liveWatch) check(now time.Time) {
	if w.first.IsZero() {
		return
	}
	giveUp, played := w.last.Add(liveWaitLimit), w.first.Add(w.audio)
	if played.After(giveUp) {
		giveUp = played
	}
	w.stalled = w.stalled || now.After(giveUp)
}

func (w *liveWatch) add(at time.Time, d time.Duration) {
	w.check(at)
	if w.first.IsZero() {
		w.first = at
	}
	w.last = at
	w.audio += d
}

// move says why the live app would have moved the call, or "". An interrupted line is never a reason
// by itself: the live app replaces the connection instead.
func (w *liveWatch) move(r lineResult) string {
	broke := r.err != "" && !r.interrupted
	if broke {
		w.check(r.endAt)
	}
	switch {
	case r.cancelled:
		return ""
	case r.started && r.first > liveWaitLimit, !r.started && r.endAt.Sub(r.textAt) > liveWaitLimit:
		return moveSlow
	case w.stalled:
		return moveStall
	case broke:
		return moveFailed
	}
	return ""
}

func (s *simStep) addMove(callID int64, why string) {
	if s.moves == nil {
		s.moves, s.movedCalls = map[string]int{}, map[int64]bool{}
	}
	s.moves[why]++
	s.movedCalls[callID] = true
}
