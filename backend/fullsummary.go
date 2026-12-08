package main

import (
	"fmt"
	"slices"
)

// fullSummary says in plain words what a full call simulation found. ttsLimitMs is the Call simulation's
// first-audio limit and f.SttMaxReplyMs the STT simulation's reply limit: each side is judged by its own.
func fullSummary(ph SimPhaseSnapshot, f FullOptions, ttsLimitMs float64) []string {
	var measured []SimStepSnapshot
	for _, s := range ph.Steps {
		if s.Full != nil && s.Full.Turns > 0 {
			measured = append(measured, s)
		}
	}
	var out []string
	errs := map[string]int{}
	for _, s := range ph.Steps {
		for _, e := range s.Errors {
			if msg, ok := e[0].(string); ok {
				errs[msg]++
			}
		}
	}
	if len(measured) == 0 {
		return append([]string{"No caller turns were measured."}, sttErrorAdvice(errs)...)
	}
	stepAt := func(calls int) *SimStepSnapshot {
		i := slices.IndexFunc(measured, func(s SimStepSnapshot) bool { return s.Calls == calls })
		if i < 0 {
			return nil
		}
		return &measured[i]
	}

	switch {
	case ph.Passed > 0 && ph.FailedAt > 0:
		out = append(out, fmt.Sprintf("Your voice and speech-to-text kept up together with %d calls at once, but not with %d.", ph.Passed, ph.FailedAt))
	case ph.Passed > 0:
		out = append(out, fmt.Sprintf("Your voice and speech-to-text kept up together at every step, up to %d calls at once. Their limit together is higher than this test went.", ph.Passed))
	case ph.FailedAt > 0:
		out = append(out, fmt.Sprintf("Your voice and speech-to-text didn't keep up together even at %d calls, the lowest step.", ph.FailedAt))
	}

	// How long callers waited, and what that wait is made of.
	ref := stepAt(ph.Passed)
	if ref == nil {
		ref = &measured[0]
	}
	if w := ref.Full.WaitMs; w["p50"] > 0 {
		line := fmt.Sprintf("At %d calls, callers waited %d ms for the bot after they stopped talking, and 95 in 100 within %d ms (the limit is %g ms).",
			ref.Calls, w["p50"], w["p95"], f.limitMs())
		line += fmt.Sprintf(" Of that, %g ms is the live app's wait before it asks for the words, about %d ms is the speech-to-text and about %d ms is the voice starting",
			f.CommitMs, ref.Full.SttReplyMs["p50"], ref.Full.TtsFirstMs["p50"])
		if f.ThinkingMs > 0 {
			line += fmt.Sprintf(", plus %g ms thinking time.", f.ThinkingMs)
		} else {
			line += ". It doesn't include your LLM: set a thinking time to add it."
		}
		out = append(out, line)
	}

	// A side already over its own limit while the step still passed: the first to look at as calls grow.
	if ref.Status == "passed" {
		if v := ref.Full.TtsFirstMs["p95"]; float64(v) > ttsLimitMs {
			out = append(out, fmt.Sprintf("Watch the voice: at %d calls, 95 in 100 bot lines took up to %d ms to start, already over its own limit of %g ms.", ref.Calls, v, ttsLimitMs))
		}
		if v := ref.Full.SttReplyMs["p95"]; float64(v) > f.SttMaxReplyMs {
			out = append(out, fmt.Sprintf("Watch the speech-to-text: at %d calls, 95 in 100 replies took up to %d ms, already over its own limit of %g ms.", ref.Calls, v, f.SttMaxReplyMs))
		}
	}

	// Where it fell behind, and which side.
	if fail := stepAt(ph.FailedAt); fail != nil {
		if len(fail.Reasons) > 0 {
			out = append(out, fmt.Sprintf("At %d calls: %s.", fail.Calls, lowerFirst(fail.Reasons[0])))
		}
		fs := fail.Full
		sttP95, ttsP95 := fs.SttReplyMs["p95"], fs.TtsFirstMs["p95"]
		overS, overT := float64(sttP95) > f.SttMaxReplyMs, float64(ttsP95) > ttsLimitMs
		switch {
		case overS && overT:
			out = append(out, fmt.Sprintf("Both sides slowed down: 95 in 100 speech-to-text replies took up to %d ms (its own limit is %g ms), and 95 in 100 bot lines took up to %d ms to start (its own limit is %g ms).",
				sttP95, f.SttMaxReplyMs, ttsP95, ttsLimitMs))
		case overS:
			out = append(out, fmt.Sprintf("The speech-to-text slowed down: 95 in 100 replies took up to %d ms (its own limit is %g ms), while the voice still started within %d ms.",
				sttP95, f.SttMaxReplyMs, ttsP95))
		case overT:
			out = append(out, fmt.Sprintf("The voice slowed down: 95 in 100 bot lines took up to %d ms to start (its own limit is %g ms), while the speech-to-text still replied within %d ms.",
				ttsP95, ttsLimitMs, sttP95))
		case fs.Gappy > 0:
			out = append(out, fmt.Sprintf("The bot's voice had gaps in %d turns, so the voice is the side to look at.", fs.Gappy))
		case fs.NoFinal > 0:
			out = append(out, fmt.Sprintf("The speech-to-text didn't send the final words in time for %d turns, so it is the side to look at.", fs.NoFinal))
		}
		if first := measured[0]; first.Calls != fail.Calls && first.Full.SttReplyMs["p95"] > 0 {
			out = append(out, fmt.Sprintf("From %d to %d calls, 95 in 100 speech-to-text replies went from %d to %d ms, and the voice's start from %d to %d ms.",
				first.Calls, fail.Calls, first.Full.SttReplyMs["p95"], sttP95, first.Full.TtsFirstMs["p95"], ttsP95))
		}
	}

	if ref.Full.WordErrPct != nil {
		out = append(out, fmt.Sprintf("It got %s%% of the caller's words right at %d calls.", trimZero(100-*ref.Full.WordErrPct), ref.Calls))
	}
	out = append(out, sttErrorAdvice(errs)...)
	last := measured[len(measured)-1]
	if last.Full.UploadMbps != nil {
		out = append(out, fmt.Sprintf("Sending the callers' audio for %d calls used about %s Mbit/s of upload.", last.Calls, trimZero(*last.Full.UploadMbps)))
	}

	if ph.FailedAt > 0 {
		out = append(out, fmt.Sprintf("Next: run each one alone at %d calls (Call simulation and STT simulation pages). If each keeps up alone, they are slowing each other down on the shared GPU.", ph.FailedAt))
	} else {
		out = append(out, "Next: add bigger steps to find where they stop keeping up together, and use at least 300 s per step for the final check.")
	}
	return out
}
