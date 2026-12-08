package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// The analysis at the end of a run. Fixed rules, so the same results always give the same analysis and
// nothing leaves this PC. This file works out the facts; analysistext.go puts them into words.

const (
	sliceLen       = 10 * time.Second
	spellMinBad    = 3               // fewer bad lines in a slice is not a spell
	nearby         = 5 * time.Second // how far around a bad line to look for its cause
	slowPingOver   = 150             // ms above the usual ping
	slowPingPct    = 5.0             // share of slow or lost pings that points to the connection
	minNormalLines = 20              // good lines needed to know what is usual
	trendMinTime   = 3 * time.Minute
	trendMinLines  = 50 // in the first and last third
	roomPct        = 80 // slowest 1% above this share of the wait limit leaves little room
	mainCausePct   = 60 // share of the bad lines that makes a cause the main one
)

// Likely causes of a bad line.
const (
	causeServer     = "server"     // making the speech took too long, or the server was full
	causeConnection = "connection" // network or the server's gateway: outside the server's own timer
	causePC         = "pc"         // this PC fell behind
	causeLimit      = "limit"      // the key's limits
	causeUnclear    = "unclear"
)

type Analysis struct {
	Phases []PhaseAnalysis `json:"phases"`
}

type PhaseAnalysis struct {
	Provider    string         `json:"provider"`
	Level       string         `json:"level"` // good, warn or bad
	Headline    string         `json:"headline"`
	Summary     []Finding      `json:"summary"`
	NextSteps   []NextStep     `json:"nextSteps"`
	Comfortable int            `json:"comfortable"` // most calls that passed with room to spare, 0 if none
	Steps       []StepAnalysis `json:"steps"`
	Compared    *Comparison    `json:"compared"`
}

type Finding struct {
	Level string `json:"level"` // good, info, warn or bad
	Text  string `json:"text"`
}

type NextStep struct {
	Who  string `json:"who"` // you or admin
	Text string `json:"text"`
}

type StepAnalysis struct {
	Calls      int              `json:"calls"`
	Status     string           `json:"status"`
	From       string           `json:"from"` // UTC, like every time here
	MeasuredS  float64          `json:"measuredS"`
	Lines      int              `json:"lines"`
	Bad        int              `json:"bad"`
	SliceS     int              `json:"sliceS"`
	Timeline   []Slice          `json:"timeline"`
	Spells     []Spell          `json:"spells"`
	Throughout bool             `json:"throughout"` // bad for most of the step, so it isn't a spell
	Cause      string           `json:"cause"`      // the main cause, "mixed", or "" without bad lines
	Causes     []Count          `json:"causes"`
	CallCauses []Count          `json:"callCauses"` // calls that couldn't connect or dropped
	Trend      *Trend           `json:"trend"`      // null: too short to tell
	WaitMs     map[string]int64 `json:"waitMs"`           // text sent -> first audio
	NoNetMs    map[string]int64 `json:"withoutNetworkMs"` // the same without the network to this PC: what lines are judged on
	ServerMs   map[string]int64 `json:"serverMs"`         // the server's own part of it
	OutsideMs  map[string]int64 `json:"outsideMs"`  // the rest
	PingMs     map[string]int64 `json:"pingMs"`
	Pings      int              `json:"pings"`
	SlowPings  int              `json:"slowPings"`
	LostPings  int              `json:"lostPings"`
	PCChecked  bool             `json:"pcChecked"`
	PCWorstMs  int64            `json:"pcWorstMs"`
	PCPauses   int              `json:"pcPauses"`
	Moves      []Count          `json:"moves"` // lines after which the live app would have moved the call to Deepgram
	MovedLines int              `json:"movedLines"`
	MovedCalls int              `json:"movedCalls"`
	SlowStops  int              `json:"slowStops"`
	Incomplete int              `json:"incomplete"`
	Groups     []Group          `json:"groups"`

	// Match live app only
	SessionsPeak int              `json:"sessionsPeak"`
	AheadLines   int              `json:"aheadLines"`
	AheadFailed  int              `json:"aheadFailed"`
	AheadFirstMs map[string]int64 `json:"aheadFirstMs"`
	AheadCauses  []Count          `json:"aheadCauses"`
	SaidLive     int              `json:"saidLive"`

	selfHosted bool // Deepgram calls have nothing to move to
}

type Count struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

// Slice is the lines that began within sliceLen.
type Slice struct {
	At       int              `json:"at"` // seconds since the step's start
	Lines    int              `json:"lines"`
	Bad      int              `json:"bad"`
	Late     int              `json:"late"`
	Gaps     int              `json:"gaps"`
	Failed   int              `json:"failed"`
	FirstMs  map[string]int64 `json:"firstMs"`
	NoNetMs  map[string]int64 `json:"withoutNetworkMs"`
	ServerMs map[string]int64 `json:"serverMs"`
	PingMs   int64            `json:"pingMs"` // slowest, -1 if none was answered
	Lost     int              `json:"lost"`   // pings
	PCMs     int64            `json:"pcMs"`   // longest pause of this PC
}

// Spell is a short time with many bad lines. It runs from its first bad line to its last one.
type Spell struct {
	From       string  `json:"from"`
	To         string  `json:"to"`
	Seconds    float64 `json:"seconds"`
	Lines      int     `json:"lines"`
	Bad        int     `json:"bad"`
	Calls      int     `json:"calls"` // with a bad line
	Voices     int     `json:"voices"`
	WorstGapMs int64   `json:"worstGapMs"`
	SlowestMs  int64   `json:"slowestMs"`
	Cause      string  `json:"cause"`
	Causes     []Count `json:"causes"`

	from, to time.Time
}

// Trend compares the typical wait in the first and last third of a step.
type Trend struct {
	FirstMs int64  `json:"firstMs"`
	LastMs  int64  `json:"lastMs"`
	Change  string `json:"change"` // slower, faster or same
}

type Group struct {
	Kind    string           `json:"kind"` // length or moment
	Name    string           `json:"name"`
	Lines   int              `json:"lines"`
	Good    int              `json:"good"`
	FirstMs map[string]int64 `json:"firstMs"`
}

func share(n, of int) float64 { return 100 * float64(n) / float64(max(of, 1)) }

func median(values []int64) int64 { return percentiles(values)["p50"] }

// ------------------------------------------------------------------- causes

// normalTimes is what good lines usually take, in ms, to see which part of a late line was slow.
type normalTimes struct {
	known           bool
	server, outside int64
	ping            int64 // -1 if unknown
}

// normalTimes comes from the smallest step with enough good lines, before load changes the times.
func (p *SimPhase) normalTimes() normalTimes {
	n := normalTimes{ping: -1}
	for _, s := range p.steps {
		var server, outside, pings []int64
		for _, r := range s.recs {
			if r.result == "ok" && r.server >= 0 {
				server, outside = append(server, r.server), append(outside, max(r.wait()-r.server, 0))
			}
		}
		if !n.known && len(server) >= minNormalLines {
			n.known, n.server, n.outside = true, median(server), median(outside)
		}
		for _, g := range s.pings {
			if !g.lost {
				pings = append(pings, g.ms)
			}
		}
		if m := median(pings); len(pings) >= 3 && (n.ping < 0 || m < n.ping) {
			n.ping = m
		}
	}
	return n
}

// failureCause reads the cause from the message of a failed line or call.
func failureCause(msg string) string {
	msg = strings.ToLower(msg)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(msg, w) })
	}
	switch {
	case has("http 429", "rate_limited", "too_many_"):
		return causeLimit
	case has("http 500", "http 502", "http 503", "server_busy", "engine_error", "engine_starting", "queue_full", "internal_error"):
		return causeServer
	}
	return causeUnclear
}

func (n normalTimes) slowPing(g pingRec) bool {
	return g.lost || n.ping >= 0 && g.ms > n.ping+slowPingOver
}

// causeOf needs the step's records in time order (see sortRecords).
func (s *simStep) causeOf(r lineRec, o SimOptions, n normalTimes) string {
	switch r.result {
	case "late":
		cause := lateCause(r, int64(o.MaxWaitMs), n)
		over := time.Duration(float64(r.wait())-o.MaxWaitMs) * time.Millisecond
		if cause != causeServer && s.pausedFor(r.at, r.heard) >= max(pcPauseMin, over) {
			return causePC
		}
		if cause == causeUnclear && r.server < 0 && s.slowPingsNear(r.at, r.heard, n) {
			return causeConnection
		}
		return cause
	case "gaps": // the server gives no times for later audio, so look at what else happened then
		if s.pausedFor(r.heard, r.end) >= max(pcPauseMin, time.Duration(r.gap)*time.Millisecond/2) {
			return causePC
		}
		if s.slowPingsNear(r.heard, r.end, n) {
			return causeConnection
		}
		if s.serverNear(r.heard, r.end) >= int64(o.MaxWaitMs) {
			return causeServer
		}
		return causeUnclear
	}
	return r.cause
}

// lateCause compares the server's own time with the rest of the wait (without the usual network trip).
// If neither is over the limit by itself, the part that grew at least twice as much as the other is the
// likely cause.
func lateCause(r lineRec, limit int64, n normalTimes) string {
	if r.server < 0 {
		return causeUnclear
	}
	server, outside := r.server, max(r.wait()-r.server, 0)
	if server < limit && outside < limit && n.known {
		server, outside = max(server-n.server, 0), max(outside-n.outside, 0)
	}
	switch {
	case server > 0 && (server >= limit || server >= 2*outside):
		return causeServer
	case outside > 0 && (outside >= limit || outside >= 2*server):
		return causeConnection
	}
	return causeUnclear
}

// pausedFor is this PC's longest pause that overlaps the given time.
func (s *simStep) pausedFor(from, to time.Duration) time.Duration {
	var longest time.Duration
	for _, p := range s.stalls {
		if p.from <= to && p.to >= from {
			longest = max(longest, p.to-p.from)
		}
	}
	return longest
}

func (s *simStep) slowPingsNear(from, to time.Duration, n normalTimes) bool {
	total, slow := 0, 0
	first := sort.Search(len(s.pings), func(i int) bool { return s.pings[i].at >= from-nearby })
	for _, g := range s.pings[first:] {
		if g.at > to+nearby {
			break
		}
		total++
		if n.slowPing(g) {
			slow++
		}
	}
	return slow > 0 && share(slow, total) >= slowPingPct
}

// serverNear is the server's typical own time for the lines sent around then, 0 if unknown.
func (s *simStep) serverNear(from, to time.Duration) int64 {
	var values []int64
	first := sort.Search(len(s.recs), func(i int) bool { return s.recs[i].at >= from-nearby })
	for _, r := range s.recs[first:] {
		if r.at > to+nearby {
			break
		}
		if r.server >= 0 {
			values = append(values, r.server)
		}
	}
	return median(values)
}

// counted sorts by count. The main cause needs most of the total; otherwise it is "mixed".
func counted(m map[string]int) []Count {
	out := []Count{}
	for name, n := range m {
		out = append(out, Count{name, n})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].N > out[b].N || out[a].N == out[b].N && out[a].Name < out[b].Name })
	return out
}

func mainCause(causes []Count) string {
	total := 0
	for _, c := range causes {
		total += c.N
	}
	switch {
	case total == 0:
		return ""
	case share(causes[0].N, total) >= mainCausePct:
		return causes[0].Name
	}
	return "mixed"
}

// ------------------------------------------------------------------- one step

func (s *simStep) sortRecords() {
	sort.SliceStable(s.recs, func(a, b int) bool { return s.recs[a].at < s.recs[b].at })
	sort.SliceStable(s.pings, func(a, b int) bool { return s.pings[a].at < s.pings[b].at })
}

func (s *simStep) analyse(o SimOptions, n normalTimes) StepAnalysis {
	s.sortRecords()
	out := StepAnalysis{Calls: s.calls, Status: s.status, From: utc(s.start), MeasuredS: *round1(s.end.Sub(s.start).Seconds()),
		Lines: len(s.recs), SliceS: int(sliceLen.Seconds()), CallCauses: counted(s.callCauses), WaitMs: percentiles(s.first),
		Pings: len(s.pings), PCChecked: s.pcTicks > 0, PCWorstMs: s.pcWorst.Milliseconds(), PCPauses: len(s.stalls),
		Moves: counted(s.moves), MovedCalls: len(s.movedCalls), SlowStops: s.slowStops, Incomplete: s.incomplete,
		SessionsPeak: int(s.sessionsPeak), AheadLines: s.aheadLines, AheadFailed: s.aheadFailed,
		AheadFirstMs: percentiles(s.aheadFirst), AheadCauses: counted(s.aheadCauses), SaidLive: s.saidLive}
	for _, c := range s.moves {
		out.MovedLines += c
	}

	causes, tally := make([]string, len(s.recs)), map[string]int{}
	var noNet, server, outside, pings []int64
	for i, r := range s.recs {
		if r.result != "ok" {
			causes[i] = s.causeOf(r, o, n)
			tally[causes[i]]++
			out.Bad++
		}
		if w := r.wait(); w >= 0 {
			noNet = append(noNet, w)
		}
		if r.server >= 0 && r.first >= 0 {
			server, outside = append(server, r.server), append(outside, r.first-r.server)
		}
	}
	for _, g := range s.pings {
		switch {
		case g.lost:
			out.LostPings++
		case n.slowPing(g):
			out.SlowPings++
		}
		if !g.lost {
			pings = append(pings, g.ms)
		}
	}
	out.NoNetMs, out.ServerMs, out.OutsideMs, out.PingMs = percentiles(noNet), percentiles(server), percentiles(outside), percentiles(pings)
	out.Causes = counted(tally)
	out.Cause = mainCause(out.Causes)
	out.Timeline = s.timeline()
	out.Spells, out.Throughout = s.spells(out.Timeline, causes, o)
	out.Trend = s.trend()
	out.Groups = s.groups()
	return out
}

func (s *simStep) timeline() []Slice {
	// A step ends a moment late, which isn't worth a slice of its own.
	count := max(int((s.end.Sub(s.start)+sliceLen-time.Second)/sliceLen), 1)
	at := func(d time.Duration) int { return min(int(d/sliceLen), count-1) }
	out := make([]Slice, count)
	first, noNet, server := make([][]int64, count), make([][]int64, count), make([][]int64, count)
	for i := range out {
		out[i].At, out[i].PingMs = i*int(sliceLen.Seconds()), -1
	}
	for _, r := range s.recs {
		i := at(r.at)
		c := &out[i]
		c.Lines++
		switch r.result {
		case "late":
			c.Late++
		case "gaps":
			c.Gaps++
		case "failed":
			c.Failed++
		}
		if r.result != "ok" {
			c.Bad++
		}
		if r.first >= 0 {
			first[i], noNet[i] = append(first[i], r.first), append(noNet[i], r.wait())
		}
		if r.server >= 0 {
			server[i] = append(server[i], r.server)
		}
	}
	for _, g := range s.pings {
		if c := &out[at(g.at)]; g.lost {
			c.Lost++
		} else {
			c.PingMs = max(c.PingMs, g.ms)
		}
	}
	for _, p := range s.stalls {
		c := &out[at(p.from)]
		c.PCMs = max(c.PCMs, (p.to - p.from).Milliseconds())
	}
	for i := range out {
		out[i].FirstMs, out[i].NoNetMs, out[i].ServerMs = percentiles(first[i]), percentiles(noNet[i]), percentiles(server[i])
	}
	return out
}

// spells joins bad slices with at most one better slice between them. If most of the step is bad,
// there are no separate spells, only a bad step.
func (s *simStep) spells(timeline []Slice, causes []string, o SimOptions) ([]Spell, bool) {
	var bad []int
	for i, c := range timeline {
		if c.Bad >= spellMinBad && share(c.Bad, c.Lines) > 100-o.GoodPct {
			bad = append(bad, i)
		}
	}
	out := []Spell{}
	if len(timeline) >= 3 && share(len(bad), len(timeline)) >= 70 {
		return out, true
	}
	for i := 0; i < len(bad); {
		j := i
		for j+1 < len(bad) && bad[j+1]-bad[j] <= 2 {
			j++
		}
		out = append(out, s.spell(bad[i], bad[j], len(timeline), causes))
		i = j + 1
	}
	return out, false
}

func (s *simStep) spell(firstSlice, lastSlice, slices int, causes []string) Spell {
	from, to := time.Duration(firstSlice)*sliceLen, time.Duration(lastSlice+1)*sliceLen
	if lastSlice == slices-1 {
		to = 1 << 62 // lines sent in the last moment of a step belong to its last slice
	}
	begin, end := time.Duration(-1), time.Duration(0)
	calls, voices, tally := map[int64]bool{}, map[string]bool{}, map[string]int{}
	var out Spell
	for i, r := range s.recs {
		if r.at < from || r.at >= to || r.result == "ok" {
			continue
		}
		if begin < 0 {
			begin = r.at
		}
		end = r.at
		out.Bad++
		calls[r.call], voices[r.voice] = true, true
		tally[causes[i]]++
		out.WorstGapMs, out.SlowestMs = max(out.WorstGapMs, r.gap), max(out.SlowestMs, r.first)
	}
	for _, r := range s.recs {
		if r.at >= begin && r.at <= end {
			out.Lines++
		}
	}
	out.from, out.to = s.start.Add(begin), s.start.Add(end)
	out.From, out.To, out.Seconds = utc(out.from), utc(out.to), *round1((end - begin).Seconds())
	out.Calls, out.Voices = len(calls), len(voices)
	out.Causes = counted(tally)
	out.Cause = mainCause(out.Causes)
	return out
}

// trend uses typical (median) waits, so a short bad spell doesn't look like a slowdown.
func (s *simStep) trend() *Trend {
	length := s.end.Sub(s.start)
	if length < trendMinTime {
		return nil
	}
	var early, late []int64
	for _, r := range s.recs {
		switch {
		case r.first < 0:
		case r.at < length/3:
			early = append(early, r.first)
		case r.at >= length*2/3:
			late = append(late, r.first)
		}
	}
	if len(early) < trendMinLines || len(late) < trendMinLines {
		return nil
	}
	t := &Trend{FirstMs: median(early), LastMs: median(late), Change: "same"}
	if step := max(30, t.FirstMs/10); t.LastMs >= t.FirstMs+step {
		t.Change = "slower"
	} else if t.LastMs <= t.FirstMs-step {
		t.Change = "faster"
	}
	return t
}

func lengthGroup(chars int) string {
	switch {
	case chars <= 70:
		return "Up to 70 characters"
	case chars <= 90:
		return "71 to 90 characters"
	}
	return "Over 90 characters"
}

func (s *simStep) groups() []Group {
	out := []Group{}
	for _, kind := range []struct {
		name  string
		names []string
		of    func(lineRec) string
	}{
		{"length", []string{"Up to 70 characters", "71 to 90 characters", "Over 90 characters"}, func(r lineRec) string { return lengthGroup(r.chars) }},
		{"moment", []string{momentFirst, momentAfterCut, momentOther}, func(r lineRec) string { return r.moment }},
	} {
		for _, name := range kind.names {
			g := Group{Kind: kind.name, Name: name}
			var first []int64
			for _, r := range s.recs {
				if kind.of(r) != name {
					continue
				}
				g.Lines++
				if r.result == "ok" {
					g.Good++
				}
				if r.first >= 0 {
					first = append(first, r.first)
				}
			}
			if g.Lines > 0 {
				g.FirstMs = percentiles(first)
				out = append(out, g)
			}
		}
	}
	return out
}

// ------------------------------------------------------------------- the whole run

func (p *SimPhase) analyse() PhaseAnalysis {
	snap := p.snapshot()
	p.mu.Lock()
	defer p.mu.Unlock()
	out := PhaseAnalysis{Provider: p.Provider, Steps: []StepAnalysis{}}
	normal := p.normalTimes()
	allPassed := true
	var results []stepResult
	for i, s := range p.steps {
		if s.lines == 0 && s.attempts == 0 {
			continue
		}
		a := s.analyse(p.Opts, normal)
		a.selfHosted = p.Provider != "deepgram"
		out.Steps = append(out.Steps, a)
		results = append(results, stepResult{snap.Steps[i], a})
		allPassed = allPassed && s.status == "passed"
		if allPassed && a.calm() && !tight(a, p.Opts) && s.linesFailed+s.callsFailed+len(s.movedCalls) == 0 {
			out.Comfortable = s.calls
		}
	}
	describe(&out, results, snap, p.Opts)
	return out
}

func (a StepAnalysis) calm() bool {
	return len(a.Spells) == 0 && (a.Trend == nil || a.Trend.Change != "slower")
}

// tight: the slowest 1% of lines came close to the wait limit (leaving out the network, as lines are judged).
func tight(a StepAnalysis, o SimOptions) bool {
	return float64(a.NoNetMs["p99"]) > o.MaxWaitMs*roomPct/100
}

func (s *CallSim) analyse() *Analysis {
	out := &Analysis{Phases: []PhaseAnalysis{}}
	for _, p := range s.phases {
		a := p.analyse()
		if a.Compared = compareWithLast(s.outputs, s.reportName(), s.opts, p.snapshot()); a.Compared != nil {
			describeComparison(&a)
		}
		out.Phases = append(out.Phases, a)
	}
	return out
}

// handleSimAnalysis gives null while a run is still going.
func (a *App) handleSimAnalysis(w http.ResponseWriter, r *http.Request) {
	var analysis *Analysis
	if s := a.currentSim(); s != nil {
		s.mu.Lock()
		analysis = s.analysis
		s.mu.Unlock()
	}
	writeJSON(w, 200, map[string]any{"analysis": analysis})
}

// ------------------------------------------------------------------- comparison

// Comparison is with the latest earlier run that used the same settings.
type Comparison struct {
	Report    string         `json:"report"`
	StartedAt string         `json:"startedAt"`
	Note      string         `json:"note"`
	Steps     []ComparedStep `json:"steps"`
}

type ComparedStep struct {
	Calls   int     `json:"calls"`
	GoodWas float64 `json:"goodWas"` // percent
	GoodNow float64 `json:"goodNow"`
	P50Was  int64   `json:"p50Was"`
	P50Now  int64   `json:"p50Now"`
	P99Was  int64   `json:"p99Was"`
	P99Now  int64   `json:"p99Now"`
	Change  string  `json:"change"` // better, worse, mixed, same or unsure (too few lines)
}

func finished(s SimStepSnapshot) bool { return s.Status == "passed" || s.Status == "failed" }

func compareWithLast(outputs, current string, opts SimOptions, now SimPhaseSnapshot) *Comparison {
	dir := filepath.Join(outputs, "loadtests")
	files, _ := filepath.Glob(filepath.Join(dir, "*_calls.json"))
	sort.Sort(sort.Reverse(sort.StringSlice(files))) // names start with the date and time
	opts.StopOnFail = false                          // only decides which steps run
	for _, file := range files {
		if filepath.Base(file) >= current {
			continue
		}
		var old SimSnapshot
		raw, err := os.ReadFile(file)
		if err != nil || json.Unmarshal(raw, &old) != nil || old.Options == nil {
			continue
		}
		old.Options.StopOnFail = false
		if *old.Options != opts {
			continue
		}
		for _, ph := range old.Phases {
			// Older reports counted the network to this PC as part of the wait, so their results aren't comparable.
			if len(ph.Steps) == 0 || ph.Steps[0].NoNetMs == nil {
				continue
			}
			if ph.Provider != now.Provider || ph.Protocol != now.Protocol || !slices.Equal(ph.Voices, now.Voices) ||
				ph.Setup != "" && ph.Setup != now.Setup {
				continue
			}
			c := &Comparison{Report: "loadtests/" + filepath.Base(file), StartedAt: old.StartedAt, Steps: []ComparedStep{}}
			if ph.Setup == "" {
				c.Note = "That older report doesn't say which server or lines it used, so check that they were the same."
			}
			for _, was := range ph.Steps {
				for _, is := range now.Steps {
					if was.Calls == is.Calls && finished(was) && finished(is) {
						c.Steps = append(c.Steps, compareStep(was, is))
					}
				}
			}
			if len(c.Steps) > 0 {
				return c
			}
		}
	}
	return nil
}

func compareStep(was, is SimStepSnapshot) ComparedStep {
	c := ComparedStep{Calls: is.Calls, GoodWas: *round1(share(was.Good, was.Lines)), GoodNow: *round1(share(is.Good, is.Lines)),
		P50Was: was.FirstMs["p50"], P50Now: is.FirstMs["p50"], P99Was: was.FirstMs["p99"], P99Now: is.FirstMs["p99"]}
	if min(was.Lines, is.Lines) < 100 {
		c.Change = "unsure"
		return c
	}
	better, worse := false, false
	note := func(change, atLeast float64) { // change: positive is better
		better, worse = better || change >= atLeast, worse || change <= -atLeast
	}
	note(share(is.Good, is.Lines)-share(was.Good, was.Lines), 1)
	note(float64(c.P50Was-c.P50Now), max(20, float64(c.P50Was)/10))
	note(float64(c.P99Was-c.P99Now), max(20, float64(c.P99Was)/10))
	switch {
	case better && worse:
		c.Change = "mixed"
	case better:
		c.Change = "better"
	case worse:
		c.Change = "worse"
	default:
		c.Change = "same"
	}
	return c
}
