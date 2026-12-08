package main

import "time"

const (
	lineFinishS  = 10.0 // a step's last lines finishing; the same as LINE_FINISH_S in CallSimTab.tsx
	oneCallLineS = 9.0  // a line plus the caller's answer; the same as ONE_CALL_LINE_S there
	oneCallPace  = 5    // after this many lines, the one-call check goes by its own pace
)

// TimeLeft is an estimate, in seconds.
type TimeLeft struct {
	TotalS float64 `json:"totalS"`
	StepS  float64 `json:"stepS"` // the step that is running, 0 between steps
	UpTo   bool    `json:"upTo"`  // a failed step would end the run sooner
}

// left is how long the step still needs. startS is how long its calls take to start. The caller
// holds the phase's lock.
func (s *simStep) left(o SimOptions, startS float64, now time.Time) float64 {
	since := func(t time.Time) float64 { return max(now.Sub(t).Seconds(), 0) }
	if o.SingleCall {
		if s.status != "measuring" {
			return 0
		}
		pace := oneCallLineS
		if s.lines >= oneCallPace {
			pace = since(s.start) / float64(s.lines)
		}
		return float64(max(s.planned-s.lines, 0)) * pace
	}
	switch s.status {
	case "waiting":
		return startS + o.HoldS + lineFinishS
	case "ramping":
		return max(startS-since(s.rampStart), 0) + o.HoldS + lineFinishS
	case "measuring":
		return max(o.HoldS-since(s.start), 0) + lineFinishS
	case "finishing":
		return max(lineFinishS-since(s.end), 0)
	}
	return 0
}

// addTimeLeft adds what this provider's steps still need.
func (p *SimPhase) addTimeLeft(out *TimeLeft, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	startS := p.Opts.RampS
	if p.live {
		startS += 1.5 * p.Opts.RingS // measuring waits for the last calls to finish ringing
	}
	failed := false
	for i, s := range p.steps {
		waiting := s.status == "waiting"
		if waiting && failed && p.Opts.StopOnFail {
			continue // about to be skipped
		}
		failed = failed || s.status == "failed"
		left := s.left(p.Opts, startS, now)
		out.TotalS += left
		if !waiting {
			out.StepS += left
		} else if i > 0 && p.Opts.StopOnFail { // a provider's first step always runs
			out.UpTo = true
		}
	}
}

// timeLeft is nil once the run is over or has been stopped.
func (s *CallSim) timeLeft(now time.Time) *TimeLeft {
	s.mu.Lock()
	going := s.running && s.finishedAt.IsZero() && s.ctx.Err() == nil
	s.mu.Unlock()
	if !going {
		return nil
	}
	var out TimeLeft
	for _, p := range s.phases {
		p.addTimeLeft(&out, now)
	}
	out.TotalS, out.StepS = *round1(out.TotalS), *round1(out.StepS)
	return &out
}
