package main

import (
	"testing"
	"time"
)

func TestTimeLeft(t *testing.T) {
	now := time.Now()
	ago := func(s float64) time.Time { return now.Add(-seconds(s)) }
	opts := SimOptions{RampS: 20, HoldS: 600, StopOnFail: true}
	step := func(status string) *simStep { return &simStep{status: status} }
	ramping := func(s float64) *simStep { return &simStep{status: "ramping", rampStart: ago(s)} }
	measuring := func(s float64) *simStep { return &simStep{status: "measuring", start: ago(s)} }
	finishing := func(s float64) *simStep { return &simStep{status: "finishing", end: ago(s)} }
	oneCall := func(lines int, s float64) *simStep {
		return &simStep{status: "measuring", start: ago(s), planned: 111, lines: lines}
	}
	phase := func(o SimOptions, steps ...*simStep) *SimPhase { return &SimPhase{Opts: o, steps: steps} }

	keepGoing, ringing, single := opts, opts, opts
	keepGoing.StopOnFail = false
	ringing.RingS = 20
	single.SingleCall = true
	live := phase(ringing, ramping(25))
	live.live = true

	for name, c := range map[string]struct {
		phases []*SimPhase
		want   TimeLeft
	}{
		"not started":                  {[]*SimPhase{phase(opts, step("waiting"))}, TimeLeft{630, 0, false}},
		"starting calls":               {[]*SimPhase{phase(opts, ramping(5))}, TimeLeft{625, 625, false}},
		"slow start":                   {[]*SimPhase{phase(opts, ramping(50))}, TimeLeft{610, 610, false}},
		"still ringing":                {[]*SimPhase{live}, TimeLeft{635, 635, false}},
		"measuring":                    {[]*SimPhase{phase(opts, measuring(400))}, TimeLeft{210, 210, false}},
		"last lines":                   {[]*SimPhase{phase(opts, finishing(4))}, TimeLeft{6, 6, false}},
		"slow last line":               {[]*SimPhase{phase(opts, finishing(40))}, TimeLeft{0, 0, false}},
		"more steps":                   {[]*SimPhase{phase(opts, step("passed"), measuring(400), step("waiting"))}, TimeLeft{840, 210, true}},
		"more steps, whatever happens": {[]*SimPhase{phase(keepGoing, step("failed"), measuring(400), step("waiting"))}, TimeLeft{840, 210, false}},
		"the rest is about to be skipped": {[]*SimPhase{phase(opts, step("failed"), step("waiting"), step("waiting"))},
			TimeLeft{0, 0, false}},
		"another provider after a failure": {[]*SimPhase{phase(opts, step("failed"), step("waiting")), phase(opts, step("waiting"))},
			TimeLeft{630, 0, false}},
		"another provider with more steps": {[]*SimPhase{phase(opts, step("passed")), phase(opts, step("waiting"), step("waiting"))},
			TimeLeft{1260, 0, true}},
		"one call, too early for its own pace": {[]*SimPhase{phase(single, oneCall(1, 60))}, TimeLeft{990, 990, false}},
		"one call, at its own pace":            {[]*SimPhase{phase(single, oneCall(11, 88))}, TimeLeft{800, 800, false}},
	} {
		sim := newCallSim(c.phases, opts, "")
		if got := sim.timeLeft(now); got == nil || *got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// The status has the time left while a run is going on, but not once it has been stopped or is over.
func TestTimeLeftInStatus(t *testing.T) {
	o := SimOptions{RampS: 5, HoldS: 60}
	start := func() *CallSim {
		p := &SimPhase{Opts: o, steps: []*simStep{{calls: 1, status: "ramping", rampStart: time.Now()}}}
		return newCallSim([]*SimPhase{p}, o, "")
	}
	if got := start().Snapshot().TimeLeft; got == nil || got.TotalS < 74 || got.TotalS > 75 || got.StepS != got.TotalS {
		t.Errorf("while running: %+v", got)
	}
	stopped, over := start(), start()
	stopped.cancel()
	over.finishedAt = time.Now() // the report is being made
	if stopped.Snapshot().TimeLeft != nil || over.Snapshot().TimeLeft != nil {
		t.Error("time left for a run that is over")
	}
}
