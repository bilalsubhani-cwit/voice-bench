package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Puts the analysis into words for someone who doesn't know how the test works. Exact figures for the
// people who run the engine are in the steps themselves.

const (
	enoughTime     = 300 // seconds per step before relying on a result
	enoughLines    = 100
	pcBusyMs       = 200 // a longer pause of this PC can change the results
	shownSpells    = 2   // per step
	standOutLines  = 50  // lines a group or voice needs before it can stand out
	standOutPoints = 5.0 // percentage points below the others
)

type stepResult struct {
	SimStepSnapshot
	a StepAnalysis
}

func commas(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return commas(n) + " " + one + "s"
}

// inSeconds writes ms as seconds, such as 0.44 or 1.5. It rounds down, so a pass never looks like a fail.
func inSeconds(ms int64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", float64(ms/10)/100), "0"), ".")
}

func percent(n, of int) string {
	v := share(n, of)
	if n < of && v > 99.9 {
		return "over 99.9%"
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + "%"
}

func clock(from, to time.Time) string {
	a, b := from.Format("15:04:05"), to.Format("15:04:05")
	if a == b {
		return a
	}
	return a + "–" + b
}

// causeWords finish "the most likely cause is ...".
var causeWords = map[string]string{
	causeServer:     "the TTS server: it took too long to make the speech, or was too busy",
	causeConnection: "the network or the server's gateway, not the part that makes the speech",
	causePC:         "this PC: it paused at the same time. These results may not show how the server really did",
	causeLimit:      "the API key's limits: the server refused some requests",
}

func causeSentence(cause string) string {
	if words, ok := causeWords[cause]; ok {
		return "The most likely cause is " + words + "."
	}
	if cause == "mixed" {
		return "There was no single main cause."
	}
	return "The test can't tell what caused this."
}

// problems lists what went wrong in a step, such as "28 started late, 61 had gaps".
func (r stepResult) problems() string {
	var parts []string
	add := func(n int, what string) {
		if n > 0 {
			parts = append(parts, commas(n)+" "+what)
		}
	}
	add(r.Late, "started late")
	add(r.Gappy, "had gaps")
	add(r.LinesFailed, "failed")
	return strings.Join(parts, ", ")
}

// describe writes the headline, the summary and what to do next.
func describe(out *PhaseAnalysis, steps []stepResult, snap SimPhaseSnapshot, o SimOptions) {
	out.Level, out.Summary, out.NextSteps = "good", []Finding{}, []NextStep{}
	rank := map[string]int{"good": 0, "info": 0, "warn": 1, "bad": 2}
	say := func(level, format string, args ...any) {
		out.Summary = append(out.Summary, Finding{level, fmt.Sprintf(format, args...)})
		if rank[level] > rank[out.Level] {
			out.Level = level
		}
	}
	todo := func(who, format string, args ...any) {
		step := NextStep{who, fmt.Sprintf(format, args...)}
		for _, s := range out.NextSteps {
			if s == step {
				return
			}
		}
		out.NextSteps = append(out.NextSteps, step)
	}
	if len(steps) == 0 {
		out.Level, out.Headline = "warn", "There is nothing to analyse: the test stopped before it measured anything."
		return
	}

	var best, failed, stopped *stepResult
	for i := range steps {
		switch s := &steps[i]; {
		case s.Calls == snap.FailedAt:
			failed = s
		case s.Calls == snap.Passed:
			best = s
		case s.Status == "stopped":
			stopped = s
		}
	}
	// With "Stop at the first failing step" off, more calls can pass after fewer failed.
	var above *stepResult
	for i := range steps {
		if s := &steps[i]; failed != nil && s.Status == "passed" && s.Calls > failed.Calls {
			above = s
		}
	}
	out.Headline = headline(best, failed, stopped, above, o)
	if failed != nil {
		out.Level = "warn" // a test that looks for the limit is meant to find it
		if best == nil && above == nil {
			out.Level = "bad"
		}
	}
	if above != nil {
		todo("you", "Run the test again. %s passed after %d failed, so the failure may have been a short problem and not the limit.",
			plural(above.Calls, "call"), failed.Calls)
	}

	// How it went.
	say("info", "A line is one thing the agent says. A good line starts within %s seconds and plays without gaps.", inSeconds(int64(o.MaxWaitMs)))
	if ping := steps[0].a.PingMs["p50"]; ping >= 10 {
		say("info", "The network between this PC and the server isn't counted in the wait, because it depends on where the test runs from. Here it took about %s seconds for each line.", inSeconds(ping))
	}
	for _, s := range []*stepResult{best, failed, above, stopped} {
		if s == nil || s.Lines == 0 {
			continue
		}
		text := fmt.Sprintf("At %s, %s of %s lines were good (%s).", plural(s.Calls, "call"), commas(s.Good), commas(s.Lines), percent(s.Good, s.Lines))
		if s.Good < s.Lines {
			text += " Of the others: " + s.problems() + "."
			if s.Late+s.Gappy+s.LinesFailed > s.Lines-s.Good {
				text += " Some lines had more than one problem."
			}
		}
		if s.NetworkLate > 0 {
			text += fmt.Sprintf(" Another %s started late only because of the network to this PC. They count as on time.", plural(s.NetworkLate, "line"))
		}
		level := map[string]string{"passed": "good", "failed": "warn"}[s.Status]
		say(firstNonEmpty(level, "info"), "%s", text)
	}
	if best != nil && best.Lines > 0 {
		p99 := best.a.NoNetMs["p99"]
		wait := inSeconds(p99)
		if over := float64(p99) > o.MaxWaitMs; over {
			say("warn", "At %s, the slowest 1%% of lines took at least %s seconds to start, leaving out the network, which is over the %s-second limit.",
				plural(best.Calls, "call"), wait, inSeconds(int64(o.MaxWaitMs)))
		} else if tight(best.a, o) {
			say("warn", "There was little room to spare at %s: the slowest 1%% of lines took at least %s seconds to start, leaving out the network, and the limit is %s.",
				plural(best.Calls, "call"), wait, inSeconds(int64(o.MaxWaitMs)))
		} else {
			say("good", "Waits were well inside the limit at %s: leaving out the network, about 99%% of lines started within %s seconds, and the limit is %s.",
				plural(best.Calls, "call"), inSeconds(p99+9), inSeconds(int64(o.MaxWaitMs)))
		}
		if out.Comfortable > 0 && out.Comfortable < best.Calls {
			say("info", "The most calls that passed with room to spare was %d.", out.Comfortable)
		}
	}

	// What went wrong, and when.
	for _, s := range steps {
		at := plural(s.Calls, "call")
		for _, sp := range s.a.Spells[:min(len(s.a.Spells), shownSpells)] {
			hides := ""
			if s.Status == "passed" {
				hides = " The overall pass hides this."
			}
			worst := ""
			if sp.WorstGapMs >= 1000 {
				worst = fmt.Sprintf(" The worst line had %s seconds of silence.", inSeconds(sp.WorstGapMs))
			}
			say("warn", "There was a bad spell at %s, at %s by this PC's clock. %s of %s lines that started then were bad, in %s.%s%s %s",
				at, clock(sp.from.Local(), sp.to.Local()), commas(sp.Bad), commas(sp.Lines), plural(sp.Calls, "call"), worst, hides, causeSentence(sp.Cause))
			adviseOn(sp.Cause, fmt.Sprintf("at %s UTC on %s", clock(sp.from.UTC(), sp.to.UTC()), sp.from.UTC().Format("2 January 2006")), todo)
		}
		if more := len(s.a.Spells) - shownSpells; more > 0 {
			say("warn", "There were %d more bad spells at %s. They are all in the engine details.", more, at)
		}
		// The failed step needs a cause even when there was no separate spell.
		if s.Status == "failed" && len(s.a.Spells) == 0 && s.a.Bad > 0 {
			say("warn", "At %s, problems were spread across the test. %s", at, causeSentence(s.a.Cause))
			adviseOn(s.a.Cause, fmt.Sprintf("at %s UTC on %s", clock(stepTimes(s.a)), s.a.From[:10]), todo)
		}
		if s.CallsFailed > 0 {
			cause := mainCause(s.a.CallCauses)
			say("warn", "At %s, %s could not connect or got cut off. %s", at, plural(s.CallsFailed, "call"), causeSentence(cause))
			if cause == causeLimit {
				adviseOn(cause, "", todo)
			}
		}
		if s.GapsBetween > 0 {
			say("warn", "At %s, %s of the %s with gaps had the gap between sentences: the next sentence arrived after the one before it had finished playing.",
				at, commas(s.GapsBetween), plural(s.Gappy, "line"))
			trip := ""
			if ping := s.a.PingMs["p50"]; ping >= 10 {
				trip = fmt.Sprintf(" (about %s seconds there and back from this PC)", inSeconds(ping))
			}
			todo("admin", "If the engine holds back later sentences until just before the one playing ends, give it more margin. The audio still has to cross the network to the caller%s.", trip)
		}
		if s.Incomplete > 0 {
			say("warn", "At %s, some speech was missing from %s. We count that as failed. The server's warnings are listed under errors.",
				at, plural(s.Incomplete, "line"))
			todo("admin", "Check the engine's logs for the warnings listed under errors. Each one means that speech was lost.")
		}
		if t := s.a.Trend; t != nil && t.Change == "slower" {
			say("warn", "Speech got slower during the test at %s: the typical wait rose from %s to %s seconds.", at, inSeconds(t.FirstMs), inSeconds(t.LastMs))
			todo("admin", "Check whether GPU memory, temperature or the queue kept rising during the test at %s. Then run it again for longer.", at)
		}
		if text := s.standsOut(); text != "" {
			say("warn", "At %s, %s", at, text)
		}
		if s.a.selfHosted && s.MovedCalls > 0 {
			say("warn", "In the live app, up to %s of %s at %s would have switched to Deepgram, because speech was slow, stopped part-way or failed.",
				commas(s.MovedCalls), plural(s.CallsHeard, "call"), at)
			todo("you", "Make sure Deepgram has room for the calls that would switch to it, and that the live app's limits are still right. They are provisional.")
		}
		if s.a.selfHosted && s.SlowStops > 0 {
			say("info", "At %s, the server was slow to confirm %s. The live app would have opened a new connection each time.", at, plural(s.SlowStops, "interruption"))
		}
		if s.AheadFailed > 0 && share(s.AheadFailed, s.AheadLines) >= maxFailedPct {
			cause := mainCause(s.a.AheadCauses)
			say("warn", "%s of %s lines made ahead over HTTP failed at %s. Callers may wait longer, because the live app makes greetings and replies again live, or skips a filler. %s",
				commas(s.AheadFailed), commas(s.AheadLines), at, causeSentence(cause))
			todo("admin", "Check why HTTP lines (/v1/audio/speech) failed. The messages are listed under errors. Each answer must also have the X-Encoding and X-Sample-Rate headers, or the live app won't use it.")
		}
		if s.a.PCWorstMs >= pcBusyMs {
			say("warn", "This PC fell behind by up to %s seconds at %s, which can make the server look slower than it is.", inSeconds(s.a.PCWorstMs), at)
			todo("you", "Close other programs, or run the test from the computer that will handle the calls, and compare.")
		}
		if s.Cached > 0 {
			say("warn", "At %s, %s reused saved audio, so the server may handle fewer calls than shown.", at, plural(s.Cached, "line"))
			todo("you", "Turn on \"Fresh audio for every line\" and run the test again.")
		}
	}

	// How far to trust it.
	if !o.SingleCall {
		if best != nil && failed != nil && above == nil && failed.Calls-best.Calls > 1 {
			todo("you", "The limit is between %d and %d calls. Test a number in between to find it more closely.", best.Calls, failed.Calls)
		}
		for _, s := range []*stepResult{best, failed} {
			if s == nil || s.MeasuredS >= enoughTime && s.Lines >= enoughLines {
				continue
			}
			say("info", "This is an early result: the step with %s was measured for only %.0f seconds (%s). Problems that build up slowly won't show.",
				plural(s.Calls, "call"), s.MeasuredS, plural(s.Lines, "line"))
			todo("you", "Measure each step for at least %d seconds before you rely on the result.", enoughTime)
			break
		}
	}
	if len(out.NextSteps) == 0 && out.Level == "good" {
		todo("you", "Nothing needs fixing from this test. Run it again after any change to the engine, with the same settings, to compare.")
	}
}

func headline(best, failed, stopped, above *stepResult, o SimOptions) string {
	spell := func(s *stepResult) string {
		if len(s.a.Spells) > 0 {
			return ", but there was a bad spell"
		}
		return ""
	}
	switch {
	case o.SingleCall && best != nil:
		return "The one-call check passed" + spell(best) + "."
	case o.SingleCall && failed != nil:
		return "The one-call check did not pass."
	case above != nil:
		return fmt.Sprintf("%s at once did not pass, but %s passed later. Run the test again to be sure.",
			plural(failed.Calls, "call"), plural(above.Calls, "call"))
	case best != nil && failed != nil:
		return fmt.Sprintf("%s at once passed%s. %d calls did not.", plural(best.Calls, "call"), spell(best), failed.Calls)
	case best != nil && stopped != nil:
		return fmt.Sprintf("%s at once passed%s. The test was stopped early, so this covers only part of it.", plural(best.Calls, "call"), spell(best))
	case best != nil:
		return fmt.Sprintf("%s at once passed%s.", plural(best.Calls, "call"), spell(best))
	case failed != nil:
		return fmt.Sprintf("The test did not pass, even at its lowest level (%s).", plural(failed.Calls, "call"))
	}
	return "The test was stopped early, so this covers only part of it."
}

func stepTimes(a StepAnalysis) (time.Time, time.Time) {
	from, _ := time.Parse(time.RFC3339, a.From)
	return from.UTC(), from.Add(seconds(a.MeasuredS)).UTC()
}

// adviseOn says who should look at what. when is in UTC, like the server's logs.
func adviseOn(cause, when string, todo func(who, format string, args ...any)) {
	switch cause {
	case causeServer:
		todo("admin", "Check GPU use, batch sizes and the engine's queue %s. Lines waited for the server itself.", when)
	case causeConnection:
		todo("admin", "Check the gateway's logs and the network %s. If both look fine, check what ttfa_ms leaves out, such as time in a queue.", when)
		todo("you", "Run the test from the computer that will handle the calls. If the problem goes away, it was this PC's connection.")
	case causePC:
		todo("you", "Close other programs, or run the test from the computer that will handle the calls, and compare.")
	case causeLimit:
		todo("admin", "Raise the key's limits on open sessions, requests a minute and speech made at once. Then run the test again.")
	default:
		todo("admin", "Check the engine, queue and gateway logs %s. Compare when each piece of speech was made with when it was sent.", when)
	}
}

// standsOut names the voices and kinds of line that did clearly worse than the rest of the step.
func (r stepResult) standsOut() string {
	var names []string
	check := func(name string, lines, good int) {
		rest, restGood := r.Lines-lines, r.Good-good
		if lines >= standOutLines && rest >= standOutLines && share(restGood, rest)-share(good, lines) >= standOutPoints {
			names = append(names, fmt.Sprintf("%s (%s good, others %s)", name, percent(good, lines), percent(restGood, rest)))
		}
	}
	for _, v := range r.Voices {
		check("the voice "+v.Voice, v.Lines, v.Good)
	}
	for _, g := range r.a.Groups {
		check("\""+strings.ToLower(g.Name[:1])+g.Name[1:]+"\"", g.Lines, g.Good)
	}
	if len(names) == 0 {
		return ""
	}
	return "these did clearly worse than the rest: " + strings.Join(names, "; ") + "."
}

func describeComparison(a *PhaseAnalysis) {
	words := map[string]string{"better": "better", "worse": "worse", "mixed": "better in some ways and worse in others",
		"same": "about the same", "unsure": "too short to compare"}
	var parts []string
	level := "info"
	for _, s := range a.Compared.Steps {
		parts = append(parts, fmt.Sprintf("%s: %s", plural(s.Calls, "call"), words[s.Change]))
		if s.Change == "worse" {
			level = "warn"
			if a.Level == "good" {
				a.Level = "warn"
			}
		}
	}
	text := fmt.Sprintf("Compared with your last run with the same settings (%s): %s.",
		strings.Replace(a.Compared.StartedAt, "T", " ", 1), strings.Join(parts, ", "))
	if a.Compared.Note != "" {
		text += " " + a.Compared.Note
	}
	a.Summary = append(a.Summary, Finding{level, text})
}
