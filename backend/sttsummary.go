package main

import (
	"fmt"
	"math"
	"strings"
)

// sttSummary is a speech-to-text run in plain words, for anyone to read, with what to do next.
func sttSummary(ph SttPhaseSnapshot, o SttOptions) []string {
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	calls := func(n int) string {
		if n == 1 {
			return "1 call"
		}
		return fmt.Sprintf("%d calls", n)
	}
	var ran []SttStepSnapshot
	for _, s := range ph.Steps {
		if s.Turns > 0 {
			ran = append(ran, s)
		}
	}
	errs := map[string]int{}
	for _, s := range ph.Steps {
		for _, e := range s.Errors {
			msg, _ := e[0].(string)
			n, _ := e[1].(int)
			errs[msg] += n
		}
	}
	if len(ran) == 0 {
		add("%s: no caller turns were measured.", ph.Name)
		if top := topErrors(errs, 1); len(top) > 0 {
			add("The most common problem: %s.", top[0][0])
		}
		return append(out, sttErrorAdvice(errs)...)
	}

	reason := func(calls int) string {
		for _, s := range ph.Steps {
			if s.Calls == calls && len(s.Reasons) > 0 {
				return lowerFirst(s.Reasons[0])
			}
		}
		return "it didn't meet the pass rule"
	}
	switch {
	case ph.Passed > 0 && ph.FailedAt > 0:
		add("%s kept up with %s at once. At %s it didn't: %s.", ph.Name, calls(ph.Passed), calls(ph.FailedAt), reason(ph.FailedAt))
	case ph.Passed > 0 && ph.Status == "done":
		add("%s kept up with every step, up to %s at once. Its limit is higher than this test went.", ph.Name, calls(ph.Passed))
	case ph.Passed > 0:
		add("%s kept up with %s at once before the run was stopped.", ph.Name, calls(ph.Passed))
	case ph.FailedAt > 0:
		add("%s didn't keep up even at %s, the lowest step: %s.", ph.Name, calls(ph.FailedAt), reason(ph.FailedAt))
	}

	// Speed, at the busiest step it handled (or the busiest it ran).
	at := ran[len(ran)-1]
	for _, s := range ran {
		if s.Calls == ph.Passed {
			at = s
		}
	}
	wait := o.CommitMs
	if ph.Provider == "deepgram" {
		wait = o.FinalizeMs
	}
	if p50, ok := at.ReplyMs["p50"]; ok {
		add("At %s, the final words came back %d ms after the call asked for them, and 95 in 100 within %d ms (the limit is %g ms).",
			calls(at.Calls), p50, at.ReplyMs["p95"], o.MaxReplyMs)
		add("Counting the %g ms the live app waits after the caller stops before it asks, the bot had the caller's words %d ms after they stopped speaking (95 in 100 within %d ms).",
			wait, at.AfterMs["p50"], at.AfterMs["p95"])
	}
	if first, last := ran[0], ran[len(ran)-1]; first.Calls != last.Calls && first.ReplyMs["p95"] > 0 {
		a, b := first.ReplyMs["p95"], last.ReplyMs["p95"]
		if float64(b) > 1.5*float64(a) && b-a > 50 {
			add("It slowed down with load: from %s to %s, the slowest replies (95 in 100) went from %d ms to %d ms.", calls(first.Calls), calls(last.Calls), a, b)
		} else {
			add("Its speed held steady with load: from %s to %s, 95 in 100 replies stayed within %d ms.", calls(first.Calls), calls(last.Calls), max(a, b))
		}
	}
	if p95 := at.PartialMs["p95"]; p95 > 1500 {
		add("While callers spoke, their first words showed up late (95 in 100 within %d ms of them starting): the server was falling behind the live audio.", p95)
	}

	// Accuracy.
	if first, last := ran[0], ran[len(ran)-1]; first.WordErrPct != nil && last.WordErrPct != nil {
		right := func(s SttStepSnapshot) string { return trimZero(100 - *s.WordErrPct) }
		if first.Calls == last.Calls {
			add("It got %s%% of the caller's words right.", right(first))
		} else {
			diff := *last.WordErrPct - *first.WordErrPct
			verdict := "so load didn't change how well it hears"
			if diff > 1 {
				verdict = "so it heard worse under load"
			}
			add("It got %s%% of the caller's words right at %s and %s%% at %s, %s.", right(first), calls(first.Calls), right(last), calls(last.Calls), verdict)
		}
		if *first.WordErrPct > 10 {
			add("Even with few calls, %s%% of words were wrong. \"Turns to check\" lists what was said and what it heard: look for names, numbers and email addresses.", trimZero(*first.WordErrPct))
		}
	}
	missing := 0
	for _, s := range ran {
		missing += s.Missing
	}
	if missing > 0 {
		add("%d caller turns got no final words within %g s. The live app then uses the last partial words, which can be cut short.", missing, sttMissingAfter.Seconds())
	}

	out = append(out, sttErrorAdvice(errs)...)
	worst, stalls := int64(0), 0
	for _, s := range ph.Steps {
		worst, stalls = max(worst, s.PcWorstMs), stalls+s.PcStalls
	}
	if worst >= 300 {
		add("This PC fell behind sending audio (up to %d ms late), so some slow results may be this PC's fault, not the server's. Close other programs, or split the calls across two PCs.", worst)
	}
	if up := at.UploadMbps; up != nil && *up > 0 {
		add("Sending the audio of %s used about %s Mbit/s of upload.", calls(at.Calls), trimZero(*up))
	}

	switch {
	case ph.FailedAt > 0:
		add("Next: show this report to the STT admin. \"Turns to check\" has every slow or missing turn with its time in UTC, to match against the server's logs and GPU graphs.")
	case ph.Passed > 0 && ph.Status == "done":
		add("Next: add bigger steps (such as %d) to find where it stops keeping up, and use at least 300 s per step for the final check.", int(math.Ceil(float64(ph.Passed)*1.5/5))*5)
	}
	return out
}

func sttErrorAdvice(errs map[string]int) []string {
	var out []string
	has := func(words ...string) bool {
		for msg := range errs {
			for _, w := range words {
				if strings.Contains(strings.ToLower(msg), w) {
					return true
				}
			}
		}
		return false
	}
	if has("401", "403") {
		out = append(out, "The server refused the key (HTTP 401 or 403). Check the key, and that it is switched on.")
	}
	if has("429") {
		out = append(out, "Some calls hit the key's own limits (HTTP 429), so this measured the key, not the server. Ask the admin to raise the key's sessions and requests per minute.")
	}
	if has("503", "server_busy") {
		out = append(out, "The server turned some calls away as busy (server_busy): its limit on calls at once was reached, or its engines were full.")
	}
	if has("engine_starting") {
		out = append(out, "Some calls came while the server's engines were still starting (engine_starting). Wait a minute after a restart before testing.")
	}
	if has("no answer within", "could not connect") {
		out = append(out, "Some calls couldn't reach the server at all. Check the address, and that this PC is allowed in (the dev server only lets the office in).")
	}
	return out
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	if len(r) > 1 && r[1] >= 'a' && r[1] <= 'z' {
		r[0] = []rune(strings.ToLower(string(r[0])))[0]
	}
	return string(r)
}

func trimZero(v float64) string {
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0")
}
