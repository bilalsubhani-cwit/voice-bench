package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const ms = time.Millisecond

func TestWarningsThatLoseSpeechFailTheLine(t *testing.T) {
	for code, lost := range map[string]bool{"engine_error": true, "QUEUE_FULL": true, "too_many_streams": true, "style_unknown": false} {
		f := &fakeTTS{chunks: []int{800}, warning: code}
		c := dialFake(t, f, "sessions")
		r := c.speak(context.Background(), "hello", 0, far())
		if r.err != "" || (r.incomplete != "") != lost || len(r.warnings) != 1 {
			t.Fatalf("%s: %+v", code, r)
		}
		s := &simStep{heard: map[int64]bool{}, errors: map[string]int{}}
		if good := s.addLine(1, r, 0, testOptions()); good == lost || (s.linesFailed == 1) != lost {
			t.Errorf("%s: good=%v, failed=%d", code, good, s.linesFailed)
		}
		if tr := newLineTrace(r, "", 1, 1, "hello", testOptions()); (tr.Result == "failed") != lost {
			t.Errorf("%s: traced as %s", code, tr.Result)
		}
		// The session still works, so the call goes on.
		if r = c.speak(context.Background(), "next", 0, far()); r.err != "" {
			t.Errorf("%s: the next line failed: %s", code, r.err)
		}
	}
}

func TestMovesToDeepgram(t *testing.T) {
	old := lineTimeout
	lineTimeout = 2 * time.Second
	defer func() { lineTimeout = old }()
	for name, c := range map[string]struct {
		f    *fakeTTS
		want string
	}{
		"on time":      {&fakeTTS{firstDelay: 300 * ms, chunks: []int{800}}, ""},
		"slow start":   {&fakeTTS{firstDelay: 1500 * ms, chunks: []int{800}}, moveSlow},
		"short stall":  {&fakeTTS{chunks: []int{800, 800}, chunkGap: 900 * ms}, ""},
		"long stall":   {&fakeTTS{chunks: []int{800, 800}, chunkGap: 1600 * ms}, moveStall},
		"still ahead":  {&fakeTTS{chunks: []int{16000, 800}, chunkGap: 1600 * ms}, ""}, // 2 s of audio in hand
		"never starts": {&fakeTTS{silent: true}, moveSlow},
		"no audio":     {&fakeTTS{chunks: []int{800}, noAudio: true}, moveFailed},
	} {
		t.Run(name, func(t *testing.T) {
			if r := dialFake(t, c.f, "sessions").speak(context.Background(), "hello", 0, far()); r.move != c.want {
				t.Errorf("move = %q, want %q (%+v)", r.move, c.want, r)
			}
		})
	}
}

func TestSlowCancelIsNotAMove(t *testing.T) {
	f := &fakeTTS{chunks: []int{8000, 8000, 8000}, chunkGap: 400 * ms, cancelDelay: 1300 * ms}
	r := dialFake(t, f, "sessions").speak(context.Background(), "hello", 500*ms, far())
	if !r.slowStop || !r.stopMeasured || r.move != "" || r.err != "" {
		t.Errorf("want only a slow stop: %+v", r)
	}
}

// ------------------------------------------------------------------- rules, on made-up results

// rec is a line sent at second sec. first and server are in ms.
func rec(sec float64, first, server int64) lineRec {
	at := seconds(sec)
	r := lineRec{at: at, heard: at + time.Duration(first)*ms, end: at + 3*time.Second, call: int64(sec), voice: "sarah",
		first: first, server: server, chars: 80, moment: momentOther, result: "ok"}
	if first > 500 {
		r.result = "late"
	}
	return r
}

func gapRec(sec float64, gap int64) lineRec {
	r := rec(sec, 280, 120)
	r.result, r.gap = "gaps", gap
	return r
}

// analysed is a finished phase with one step per list of lines, each measured for holdS seconds.
func analysed(t *testing.T, holdS float64, edit func([]*simStep), steps map[int][]lineRec) PhaseAnalysis {
	t.Helper()
	o := testOptions()
	o.HoldS = holdS
	var calls []int
	for n := range steps {
		calls = append(calls, n)
	}
	p, err := newSimPhase("chatterbox", "sessions", ProviderConfig{URL: "http://h"}, []string{"Hi."}, []string{"One."}, calls, o)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range p.steps {
		s.start = time.Date(2026, 12, 1, 11, 24, 0, 0, time.UTC)
		s.end = s.start.Add(seconds(holdS))
		s.recs = steps[s.calls]
		s.lines = len(s.recs)
		for _, r := range s.recs {
			switch r.result {
			case "ok":
				s.good++
			case "late":
				s.late++
			case "gaps":
				s.gappy++
			case "failed":
				s.linesFailed++
			}
			s.first = append(s.first, r.first)
			s.heard[r.call] = s.heard[r.call] || r.result != "ok"
			if r.move != "" {
				s.addMove(r.call, r.move)
			}
		}
	}
	if edit != nil {
		edit(p.steps)
	}
	for _, s := range p.steps {
		s.status = "passed"
		if ok, why := s.verdict(o); !ok {
			s.status, s.reasons = "failed", why
		}
	}
	p.status = "done"
	return p.analyse()
}

// steady is perSecond lines a second for the given seconds.
func steady(seconds, perSecond int, first, server int64) []lineRec {
	var out []lineRec
	for i := range seconds * perSecond {
		r := rec(float64(i)/float64(perSecond), first, server)
		r.call = int64(i % 50)
		out = append(out, r)
	}
	return out
}

func asJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestAShortBadSpellIsFoundInAPass(t *testing.T) {
	lines := steady(600, 10, 300, 150)
	bad := 0
	for i := range lines {
		if sec := lines[i].at.Seconds(); sec >= 203 && sec < 233 && i%5 == 0 {
			lines[i] = rec(sec, 700, 150) // late, and the extra time isn't the server's
			lines[i].call = int64(i)
			bad++
		}
	}
	a := analysed(t, 600, nil, map[int][]lineRec{100: lines})
	st := a.Steps[0]
	if st.Status != "passed" || a.Level != "warn" || len(st.Spells) != 1 {
		t.Fatalf("want one bad spell in a passed step: %s %s %+v", st.Status, a.Level, st.Spells)
	}
	sp := st.Spells[0]
	if bad != 60 || sp.Bad != 60 || sp.Calls != 60 || sp.Lines < 290 || sp.Lines > 300 || sp.Cause != causeConnection ||
		sp.From != "2026-12-01T11:27:23.000Z" || !strings.HasPrefix(sp.To, "2026-12-01T11:27:52") {
		t.Errorf("unexpected spell: %+v", sp)
	}
	if st.Cause != causeConnection || st.Trend == nil || st.Trend.Change != "same" {
		t.Errorf("cause %s, trend %+v", st.Cause, st.Trend)
	}
	if text := asJSON(a.Summary); !strings.Contains(text, "60 of ") || !strings.Contains(text, "overall pass hides") {
		t.Errorf("the summary should say the pass hides it: %s", text)
	}
	if text := asJSON(a.NextSteps); !strings.Contains(text, "11:27:23") || !strings.Contains(text, "UTC") {
		t.Errorf("the admin needs the time in UTC: %s", text)
	}
	if len(st.Timeline) != 60 || st.Timeline[21].Bad != 20 || st.Timeline[5].Bad != 0 || st.Timeline[5].FirstMs["p50"] != 300 {
		t.Errorf("timeline: %d slices, %+v", len(st.Timeline), st.Timeline[21])
	}
}

func TestAStepThatIsBadThroughoutIsNotASpell(t *testing.T) {
	a := analysed(t, 60, nil, map[int][]lineRec{50: steady(60, 10, 280, 120), 125: steady(60, 10, 1100, 940)})
	last := a.Steps[1]
	if a.Level != "warn" || last.Cause != causeServer || !last.Throughout || len(last.Spells) != 0 || a.Steps[0].Cause != "" {
		t.Errorf("want an overloaded server throughout: %s %+v", a.Level, last)
	}
	if !strings.Contains(a.Headline, "50 calls") || !strings.Contains(a.Headline, "125") {
		t.Errorf("headline = %q", a.Headline)
	}
}

func TestCauseOfABadLine(t *testing.T) {
	normal := normalTimes{known: true, server: 120, outside: 160, ping: 155}
	slowPings := []pingRec{{at: 9 * time.Second, ms: 600}, {at: 10 * time.Second, ms: 156}, {at: 11 * time.Second, lost: true}}
	fine := []pingRec{{at: 9 * time.Second, ms: 150}, {at: 10 * time.Second, ms: 156}}
	stall := func(from, long time.Duration) []pcStall { return []pcStall{{from, from + long}} }
	noServer := rec(10, 700, -1)
	failed := func(msg string) lineRec {
		return lineRec{at: 10 * time.Second, result: "failed", cause: failureCause(msg)}
	}
	for name, c := range map[string]struct {
		line   lineRec
		pings  []pingRec
		stalls []pcStall
		normal normalTimes
		want   string
	}{
		"slow server":                       {rec(10, 900, 740), fine, nil, normal, causeServer},
		"slow outside the server":           {rec(10, 700, 130), fine, nil, normal, causeConnection},
		"both a little slow":                {rec(10, 520, 240), fine, nil, normal, causeUnclear},
		"always a slow network":             {rec(10, 750, 130), nil, nil, normalTimes{ping: -1}, causeConnection},
		"always a slow server":              {rec(10, 1100, 940), nil, nil, normalTimes{ping: -1}, causeServer},
		"this PC paused":                    {rec(10, 700, 130), fine, stall(10*time.Second, 400*ms), normal, causePC},
		"a pause too short to explain it":   {rec(10, 900, 130), fine, stall(10*time.Second, 150*ms), normal, causeConnection},
		"a pause doesn't excuse the server": {rec(10, 900, 740), fine, stall(10*time.Second, 450*ms), normal, causeServer},
		"a pause after it was heard":        {rec(10, 700, 130), fine, stall(12*time.Second, 400*ms), normal, causeConnection},
		"gap with slow pings":               {gapRec(10, 300), slowPings, nil, normal, causeConnection},
		"gap with no sign":                  {gapRec(10, 300), fine, nil, normal, causeUnclear},
		"gap while this PC paused":          {gapRec(10, 300), fine, stall(11*time.Second, 400*ms), normal, causePC},
		"no server figure, slow pings":      {noServer, slowPings, nil, normal, causeConnection},
		"no server figure, no sign":         {noServer, fine, nil, normal, causeUnclear},
		"key limit":                         {failed("Opening the call: HTTP 429 too_many_sessions"), fine, nil, normal, causeLimit},
		"server full":                       {failed("Speech incomplete: server_busy: busy"), fine, nil, normal, causeServer},
		"other failure":                     {failed("connection lost"), fine, nil, normal, causeUnclear},
	} {
		s := &simStep{records: records{recs: []lineRec{c.line}, pings: c.pings, stalls: c.stalls}}
		if got := s.causeOf(c.line, testOptions(), c.normal); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestGapsWhileTheServerIsSlowAreTheServers(t *testing.T) {
	s := &simStep{records: records{recs: append(steady(20, 10, 1100, 940), gapRec(20, 300))}}
	if got := s.causeOf(gapRec(20, 300), testOptions(), normalTimes{known: true, server: 120, outside: 160, ping: -1}); got != causeServer {
		t.Errorf("got %s", got)
	}
}

func TestGradualSlowdownIsFound(t *testing.T) {
	var lines []lineRec
	for i := range 6000 {
		lines = append(lines, rec(float64(i)/10, 250+int64(i/50), 110))
	}
	a := analysed(t, 600, nil, map[int][]lineRec{75: lines})
	if tr := a.Steps[0].Trend; tr == nil || tr.Change != "slower" || tr.LastMs-tr.FirstMs < 60 {
		t.Errorf("trend = %+v", tr)
	}
	if a.Level != "warn" || !strings.Contains(asJSON(a.Summary), "slower") {
		t.Errorf("%s: %s", a.Level, asJSON(a.Summary))
	}
	if short := analysed(t, 60, nil, map[int][]lineRec{75: steady(60, 10, 280, 120)}); short.Steps[0].Trend != nil {
		t.Error("a minute is too short to call a trend")
	}
}

func TestACleanRunIsGoodNews(t *testing.T) {
	a := analysed(t, 600, func(steps []*simStep) { steps[0].pcWorst = 12 * ms }, map[int][]lineRec{75: steady(600, 10, 280, 120)})
	if a.Level != "good" || len(a.Steps[0].Spells) != 0 || a.Steps[0].Cause != "" || a.Steps[0].PCWorstMs != 12 {
		t.Errorf("%s %+v", a.Level, a.Steps[0])
	}
	if text := asJSON(a); strings.Contains(text, `"spells":null`) || strings.Contains(text, `"causes":null`) || strings.Contains(text, `"nextSteps":null`) {
		t.Errorf("lists must be empty, not null: %s", text)
	}
}

func TestHeadroomAndMovesAreReported(t *testing.T) {
	lines := steady(600, 10, 470, 310) // passes, but close to 500 ms
	lines[40].move = moveStall
	a := analysed(t, 600, nil, map[int][]lineRec{75: steady(600, 10, 280, 120), 100: lines})
	text := asJSON(a.Summary)
	if a.Level != "warn" || a.Comfortable != 75 || !strings.Contains(text, "little room") {
		t.Errorf("level %s, comfortable %d: %s", a.Level, a.Comfortable, text)
	}
	if st := a.Steps[1]; st.MovedLines != 1 || st.MovedCalls != 1 || !strings.Contains(text, "Deepgram") {
		t.Errorf("moves: %+v %s", st.Moves, text)
	}
}

func TestGroups(t *testing.T) {
	lines := steady(60, 4, 280, 120)
	for i := range lines {
		switch i % 4 {
		case 0:
			lines[i].chars = 60
		case 1:
			lines[i] = rec(lines[i].at.Seconds(), 800, 640)
			lines[i].chars = 110
		}
		if i%10 == 0 {
			lines[i].moment = momentFirst
		}
	}
	total := map[string]int{}
	for _, g := range analysed(t, 60, nil, map[int][]lineRec{10: lines}).Steps[0].Groups {
		total[g.Kind] += g.Lines
		if g.Name == "Over 90 characters" && (g.Good != 0 || g.Lines != 60 || g.FirstMs["p50"] != 800) {
			t.Errorf("long lines: %+v", g)
		}
	}
	if total["length"] != 240 || total["moment"] != 240 {
		t.Errorf("every line belongs to one group of each kind: %v", total)
	}
}

func TestRecordingInARealRun(t *testing.T) {
	t.Parallel()
	p, err := newSimPhase("chatterbox", "sessions", ProviderConfig{URL: serve(t, &fakeTTS{firstDelay: 60 * ms, chunks: []int{4000}})},
		[]string{"Hello there."}, []string{"One.", "Two."}, []int{10}, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	p.run(context.Background())
	s := p.steps[0]
	if len(s.recs) != s.lines || len(s.pings) == 0 || s.pcTicks == 0 {
		t.Fatalf("%d records for %d lines, %d pings, %d checks of this PC", len(s.recs), s.lines, len(s.pings), s.pcTicks)
	}
	firsts := 0
	for _, r := range s.recs {
		if r.at < 0 || r.at > seconds(p.Opts.HoldS)+time.Second || r.heard < r.at || r.end < r.heard ||
			r.server != 12 && r.server != -1 { // -1: the call hung up before the server gave its figure
			t.Fatalf("bad record: %+v", r)
		}
		if r.moment == momentFirst {
			firsts++
		}
	}
	if firsts == 0 || firsts == len(s.recs) {
		t.Errorf("%d of %d lines opened a call", firsts, len(s.recs))
	}
	a := p.analyse()
	sum := 0
	for _, slice := range a.Steps[0].Timeline {
		sum += slice.Lines
	}
	if sum != s.lines || a.Level == "bad" {
		t.Errorf("the timeline has %d of %d lines (%s)", sum, s.lines, a.Level)
	}
}

func TestComparisonUsesTheLastRunWithTheSameSettings(t *testing.T) {
	out := t.TempDir()
	dir := filepath.Join(out, "loadtests")
	_ = os.MkdirAll(dir, 0o755)
	opts := testOptions()
	saveAs := func(name string, o SimOptions, setup, status string, p50 int64, noNet map[string]int64) {
		rep := SimSnapshot{StartedAt: name, Options: &o, Phases: []SimPhaseSnapshot{{Provider: "chatterbox", Protocol: "sessions",
			Voices: []string{"sarah"}, Setup: setup, Steps: []SimStepSnapshot{{Calls: 100, Status: status, Lines: 1000, Good: 990,
				FirstMs: map[string]int64{"p50": p50, "p99": 2 * p50}, NoNetMs: noNet}}}}}
		b, _ := json.Marshal(rep)
		if err := os.WriteFile(filepath.Join(dir, name+"_calls.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	save := func(name string, o SimOptions, setup, status string, p50 int64) {
		saveAs(name, o, setup, status, p50, map[string]int64{"p50": p50 - 100})
	}
	other := opts
	other.MaxCallS = 99
	stop := opts
	stop.StopOnFail = !opts.StopOnFail // doesn't change how a step is measured
	save("2026-12-01_100000", opts, "abc", "passed", 111)
	save("2026-12-01_110000", stop, "abc", "passed", 300)
	saveAs("2026-12-01_115000", opts, "abc", "passed", 400, nil) // counted the network as part of the wait
	save("2026-12-01_120000", opts, "different lines", "passed", 222)
	save("2026-12-01_130000", other, "abc", "passed", 333)
	save("2026-12-01_140000", opts, "abc", "stopped", 444)
	_ = os.WriteFile(filepath.Join(dir, "2026-12-01_150000_calls.json"), []byte("not json"), 0o644)
	now := SimPhaseSnapshot{Provider: "chatterbox", Protocol: "sessions", Voices: []string{"sarah"}, Setup: "abc",
		Steps: []SimStepSnapshot{{Calls: 100, Status: "passed", Lines: 1000, Good: 991, FirstMs: map[string]int64{"p50": 250, "p99": 500}},
			{Calls: 125, Status: "failed", Lines: 900}}}
	c := compareWithLast(out, "2026-12-01_160000_calls.json", opts, now)
	if c == nil || !strings.Contains(c.Report, "110000") || len(c.Steps) != 1 || c.Steps[0].P50Was != 300 ||
		c.Steps[0].Change != "better" || c.Note != "" {
		t.Fatalf("comparison = %+v", c)
	}
	if c = compareWithLast(out, "2026-12-01_100000_calls.json", opts, now); c != nil {
		t.Errorf("later runs and the run itself don't count: %+v", c)
	}
	save("2026-12-01_155000", opts, "", "passed", 250) // reports from before the setup was recorded
	if c = compareWithLast(out, "2026-12-01_160000_calls.json", opts, now); c == nil || c.Note == "" || c.Steps[0].Change != "same" {
		t.Errorf("an older report needs a note: %+v", c)
	}
}

func TestSetupHidesTheServerButTellsServersApart(t *testing.T) {
	id := func(url, line string) string {
		p, err := newSimPhase("chatterbox", "sessions", ProviderConfig{URL: url, APIKey: "secret"}, []string{"Hi."}, []string{line}, []int{1}, testOptions())
		if err != nil {
			t.Fatal(err)
		}
		return p.snapshot().Setup
	}
	a := id("https://one.example/v1", "Line.")
	if a == "" || a != id("https://one.example/v1", "Line.") || a == id("https://two.example/v1", "Line.") || a == id("https://one.example/v1", "Other.") {
		t.Error("the setup must change with the server and the lines, and only then")
	}
	if strings.Contains(a, "one") || strings.Contains(a, "secret") {
		t.Errorf("setup = %q", a)
	}
}

func TestAnalysisIsSavedInTheReport(t *testing.T) {
	t.Parallel()
	p, err := newSimPhase("chatterbox", "sessions", ProviderConfig{URL: serve(t, &fakeTTS{chunks: []int{4000}}), APIKey: "secret-key"},
		[]string{"Hi."}, []string{"One."}, []int{3}, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	s := newCallSim([]*SimPhase{p}, testOptions(), t.TempDir())
	s.Run()
	raw, err := os.ReadFile(filepath.Join(s.outputs, s.report))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Analysis *Analysis }
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Analysis == nil || len(doc.Analysis.Phases) != 1 || doc.Analysis.Phases[0].Headline == "" {
		t.Fatalf("no analysis in the report: %v", err)
	}
	if strings.Contains(string(raw), "secret-key") {
		t.Error("the key must never be saved")
	}
}

func TestAPassAboveAFailedStepIsMentioned(t *testing.T) {
	bad := steady(60, 10, 280, 120)
	for i := range 60 {
		bad[100+i] = rec(bad[100+i].at.Seconds(), 700, 150)
	}
	a := analysed(t, 60, nil, map[int][]lineRec{10: bad, 40: steady(60, 10, 280, 120)})
	if a.Level != "warn" || !strings.Contains(a.Headline, "10 calls") || !strings.Contains(a.Headline, "40 calls passed") ||
		!strings.Contains(asJSON(a.NextSteps), "again") {
		t.Errorf("%s: %q %s", a.Level, a.Headline, asJSON(a.NextSteps))
	}
}

func TestAStepThatEndsAMomentLateHasNoEmptySlice(t *testing.T) {
	a := analysed(t, 60, func(steps []*simStep) { steps[0].end = steps[0].end.Add(8 * ms) }, map[int][]lineRec{10: steady(60, 10, 280, 120)})
	if n := len(a.Steps[0].Timeline); n != 6 {
		t.Errorf("60 seconds gave %d slices", n)
	}
}

func TestSlowLinesOverTheLimitAreNotCalledLittleRoom(t *testing.T) {
	lines := steady(600, 10, 280, 120)
	for i := range lines {
		if i%50 == 0 { // 2%, spread out
			lines[i] = rec(lines[i].at.Seconds(), 700, 150)
		}
	}
	a := analysed(t, 600, nil, map[int][]lineRec{75: lines})
	if text := asJSON(a.Summary); a.Level != "warn" || !strings.Contains(text, "over the 0.5") || strings.Contains(text, "little room") {
		t.Errorf("%s: %s", a.Level, text)
	}
}
