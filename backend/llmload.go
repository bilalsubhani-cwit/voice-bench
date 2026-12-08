package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// LLM load test: N people ask the LLM questions back to back, each one fresh with no chat history, and N
// is raised step by step. Every request is kept for the report.

const (
	llmFinishS     = 30.0  // a step's last answers finishing, for the time left
	maxLLMRequests = 50000 // requests kept for the report
	llmAnswerKept  = 1200  // characters of each answer kept
)

type LLMLoadOptions struct {
	MaxTokens   int     `json:"maxTokens"`
	Temperature float64 `json:"temperature"`
	MaxFirstMs  float64 `json:"maxFirstMs"` // the first word later than this is "slow"
	GoodPct     float64 `json:"goodPct"`
	System      string  `json:"system"`
	RampS       float64 `json:"rampS"`
	HoldS       float64 `json:"holdS"`
	StopOnFail  bool    `json:"stopOnFail"`
}

func (o LLMLoadOptions) validate() error {
	switch {
	case o.MaxTokens < 1 || o.MaxTokens > 8192:
		return errors.New("Longest answer must be 1-8192 tokens")
	case o.Temperature < 0 || o.Temperature > 2:
		return errors.New("Temperature must be 0-2")
	case o.MaxFirstMs < 50 || o.MaxFirstMs > 60000:
		return errors.New("Longest wait for the first word must be 50-60000 ms")
	case o.GoodPct < 50 || o.GoodPct > 100:
		return errors.New("Good answers needed must be 50-100%")
	case o.RampS < 0 || o.RampS > 600:
		return errors.New("Ramp-up must be 0-600 seconds")
	case o.HoldS < 30 || o.HoldS > 3600:
		return errors.New("Measuring time per step must be 30-3600 seconds")
	}
	return nil
}

type llmStats struct {
	requests, good, slow, failed, empty, cut int
	firstMs, totalMs                         []int64
	speed                                    []float64 // tokens a second, per answer
	tokensIn, tokensOut                      int64
	outStart, outEnd, doneStart, doneEnd     int64 // tokens written and answers finished, at the measuring's start and end
}

// LLMRequest is one question and its answer, as the report keeps it. Times are UTC.
type LLMRequest struct {
	At        string   `json:"at"`
	Users     int      `json:"users"`
	User      int64    `json:"user"`
	Result    string   `json:"result"` // good, slow, empty, failed
	Problem   string   `json:"problem,omitempty"`
	FirstMs   *int64   `json:"firstMs"`
	TotalMs   *int64   `json:"totalMs"`
	TokensIn  int      `json:"tokensIn"`
	TokensOut int      `json:"tokensOut"`
	TokPerS   *float64 `json:"tokPerS"`
	Cut       bool     `json:"cut"`
	Thought   bool     `json:"thought"`
	Prompt    string   `json:"prompt"`
	Answer    string   `json:"answer"`
}

type LLMStepSnapshot struct {
	Users       int              `json:"users"`
	Status      string           `json:"status"`
	Reasons     []string         `json:"reasons"`
	OpenAvg     float64          `json:"openAvg"`
	Requests    int              `json:"requests"`
	Good        int              `json:"good"`
	Slow        int              `json:"slow"`
	Failed      int              `json:"failed"`
	Empty       int              `json:"empty"`
	Cut         int              `json:"cut"`
	FirstMs     map[string]int64 `json:"firstMs"`
	TotalMs     map[string]int64 `json:"totalMs"`
	SpeedP50    *float64         `json:"speedP50"`    // tokens a second for one person, the middle answer
	SpeedLow    *float64         `json:"speedLow"`    // the slowest 1 in 10
	TokensPerS  *float64         `json:"tokensPerS"`  // all people together
	AnswersPerS *float64         `json:"answersPerS"` // answers finished a second
	AvgIn       *float64         `json:"avgIn"`
	AvgOut      *float64         `json:"avgOut"`
	MeasuredS   float64          `json:"measuredS"`
	Errors      [][2]any         `json:"errors"`
}

func quantile(v []float64, q float64) float64 {
	s := slices.Clone(v)
	slices.Sort(s)
	return s[int(math.Round(q*float64(len(s)-1)))]
}

func llmStep(r *rung[*llmStats]) LLMStepSnapshot {
	s := r.stats
	out := LLMStepSnapshot{Users: r.users, Status: r.status, Reasons: append([]string{}, r.reasons...), OpenAvg: r.openAvg(),
		Requests: s.requests, Good: s.good, Slow: s.slow, Failed: s.failed, Empty: s.empty, Cut: s.cut,
		FirstMs: withP95(s.firstMs), TotalMs: withP95(s.totalMs), MeasuredS: *round1(r.measuredS()), Errors: topErrors(r.errors, 8)}
	if len(s.speed) > 0 {
		out.SpeedP50, out.SpeedLow = round1(quantile(s.speed, 0.5)), round1(quantile(s.speed, 0.1))
	}
	if ok := s.requests - s.failed; ok > 0 {
		out.AvgIn, out.AvgOut = round1(float64(s.tokensIn)/float64(ok)), round1(float64(s.tokensOut)/float64(ok))
	}
	if !r.end.IsZero() && out.MeasuredS > 1 {
		out.TokensPerS = round1(float64(s.outEnd-s.outStart) / out.MeasuredS)
		out.AnswersPerS = round1(float64(s.doneEnd-s.doneStart) / out.MeasuredS)
	}
	return out
}

func llmVerdict(o LLMLoadOptions) func(r *rung[*llmStats]) (bool, []string) {
	return func(r *rung[*llmStats]) (bool, []string) {
		s := r.stats
		if s.requests == 0 {
			return false, []string{"No answers were measured"}
		}
		var why []string
		if pctOf(s.failed, s.requests) > maxFailedPct {
			why = append(why, fmt.Sprintf("%d of %d questions failed (more than %g%%)", s.failed, s.requests, maxFailedPct))
		}
		if good := pctOf(s.good, s.requests); good < o.GoodPct {
			why = append(why, fmt.Sprintf("Only %.1f%% of answers started within %g ms (needed %g%%)", good, o.MaxFirstMs, o.GoodPct))
		}
		return len(why) == 0, why
	}
}

type LLMLoad struct {
	llm     LLMTarget
	opts    LLMLoadOptions
	prompts []string
	l       *ladder[*llmStats]
	ctx     context.Context
	cancel  context.CancelFunc
	outputs string

	nextUser  atomic.Int64
	tokensOut atomic.Int64 // written, all steps
	answers   atomic.Int64 // finished, all steps

	startedAt  time.Time
	mu         sync.Mutex
	running    bool
	finishedAt time.Time
	report     string
	summary    []string
	requests   []LLMRequest
}

type LLMLoadSnapshot struct {
	Running    bool              `json:"running"`
	Stopping   bool              `json:"stopping"`
	StartedAt  string            `json:"startedAt,omitempty"`
	FinishedAt *string           `json:"finishedAt"`
	Report     *string           `json:"report"`
	TimeLeft   *TimeLeft         `json:"timeLeft,omitempty"`
	Options    *LLMLoadOptions   `json:"options"`
	Name       string            `json:"name"`
	Host       string            `json:"host"`
	Model      string            `json:"model"`
	Prompts    int               `json:"prompts"`
	Status     string            `json:"status"`
	OpenNow    int64             `json:"openNow"`
	Passed     int               `json:"passed"`
	FailedAt   int               `json:"failedAt"`
	Requests   int               `json:"requests"`
	Steps      []LLMStepSnapshot `json:"steps"`
	Summary    []string          `json:"summary"`
}

func newLLMLoad(t LLMTarget, opts LLMLoadOptions, prompts []string, steps []int, outputs string) *LLMLoad {
	ctx, cancel := context.WithCancel(context.Background())
	x := &LLMLoad{llm: t, opts: opts, prompts: prompts, ctx: ctx, cancel: cancel, outputs: outputs, startedAt: time.Now(), running: true}
	x.l = newLadder("LLM load test", steps, opts.RampS, opts.HoldS, llmFinishS, opts.StopOnFail, func() *llmStats { return &llmStats{} })
	x.l.verdict = llmVerdict(opts)
	x.l.window = func(r *rung[*llmStats], start bool) {
		if start {
			r.stats.outStart, r.stats.doneStart = x.tokensOut.Load(), x.answers.Load()
		} else {
			r.stats.outEnd, r.stats.doneEnd = x.tokensOut.Load(), x.answers.Load()
		}
	}
	return x
}

func (x *LLMLoad) Running() bool { x.mu.Lock(); defer x.mu.Unlock(); return x.running }

func (x *LLMLoad) Run() {
	defer x.cancel()
	x.l.run(x.ctx, x.user)
	x.mu.Lock()
	x.finishedAt = time.Now()
	x.mu.Unlock()
	summary := llmSummary(x.Snapshot(), x.opts, ladderErrors(x.l))
	x.mu.Lock()
	x.summary = summary
	x.mu.Unlock()
	report := x.saveReport()
	x.mu.Lock()
	x.report, x.running = report, false
	x.mu.Unlock()
}

// user asks one question after another until the run ends.
func (x *LLMLoad) user(ctx context.Context) {
	id := x.nextUser.Add(1)
	for ctx.Err() == nil {
		if wait := x.ask(ctx, id); wait > 0 {
			sleepCtx(ctx, wait)
		}
	}
}

func (x *LLMLoad) ask(ctx context.Context, id int64) time.Duration {
	prompt := x.prompts[rand.IntN(len(x.prompts))]
	var msgs []chatMsg
	if sys := strings.TrimSpace(x.opts.System); sys != "" {
		msgs = append(msgs, chatMsg{Role: "system", Content: sys})
	}
	msgs = append(msgs, chatMsg{Role: "user", Content: prompt})
	r := x.l.begin()
	at := time.Now()
	x.l.open.Add(1)
	reply, err := askLLM(ctx, x.llm, msgs, x.opts.MaxTokens, x.opts.Temperature)
	x.l.open.Add(-1)
	if ctx.Err() != nil {
		x.l.finish(r, nil)
		return 0
	}
	if err == nil {
		x.answers.Add(1)
		x.tokensOut.Add(int64(reply.tokensOut))
	}
	row := LLMRequest{At: at.UTC().Format("2006-01-02T15:04:05.000Z"), User: id, Prompt: prompt, Answer: short(reply.text, llmAnswerKept),
		TokensIn: reply.tokensIn, TokensOut: reply.tokensOut, Cut: reply.cut, Thought: reply.thought}
	switch {
	case err != nil:
		row.Result, row.Problem = "failed", err.Error()
	case reply.text == "":
		row.Result, row.Problem = "empty", "The answer was empty"
		if reply.thought {
			row.Problem += ": the model spent its tokens thinking"
		}
	case float64(reply.firstMs) > x.opts.MaxFirstMs:
		row.Result = "slow"
	default:
		row.Result = "good"
	}
	if err == nil {
		f, t := reply.firstMs, reply.totalMs
		row.FirstMs, row.TotalMs = &f, &t
		if v := reply.tokPerS(); v > 0 {
			row.TokPerS = round1(v)
		}
	}
	x.l.finish(r, func(r *rung[*llmStats]) {
		s := r.stats
		s.requests++
		row.Users = r.users
		switch row.Result {
		case "good":
			s.good++
		case "slow":
			s.slow++
		case "empty":
			s.empty++
		case "failed":
			s.failed++
			r.addError(row.Problem)
		}
		if err == nil {
			s.firstMs = append(s.firstMs, reply.firstMs)
			s.totalMs = append(s.totalMs, reply.totalMs)
			s.tokensIn += int64(reply.tokensIn)
			s.tokensOut += int64(reply.tokensOut)
			if row.TokPerS != nil {
				s.speed = append(s.speed, *row.TokPerS)
			}
		}
		if reply.cut {
			s.cut++
		}
	})
	if r != nil {
		x.mu.Lock()
		if len(x.requests) < maxLLMRequests {
			x.requests = append(x.requests, row)
		}
		x.mu.Unlock()
	}
	if err != nil {
		return callRetryWait // a failing server isn't hammered in a tight loop
	}
	return 0
}

func (x *LLMLoad) Snapshot() LLMLoadSnapshot {
	const layout = "2006-01-02T15:04:05"
	x.mu.Lock()
	out := LLMLoadSnapshot{Running: x.running, StartedAt: x.startedAt.Format(layout), Options: &x.opts, Name: x.llm.Name,
		Host: x.llm.host(), Model: x.llm.Model, Prompts: len(x.prompts), Summary: slices.Clone(x.summary), Requests: len(x.requests)}
	if out.Summary == nil {
		out.Summary = []string{}
	}
	if !x.finishedAt.IsZero() {
		f := x.finishedAt.Format(layout)
		out.FinishedAt = &f
	}
	if x.report != "" {
		r := x.report
		out.Report = &r
	}
	going := x.running && x.finishedAt.IsZero() && x.ctx.Err() == nil
	x.mu.Unlock()
	out.Stopping = out.Running && x.ctx.Err() != nil
	if going {
		out.TimeLeft = x.l.timeLeft(time.Now())
	}
	out.OpenNow = x.l.open.Load()
	x.l.mu.Lock()
	out.Status = x.l.status
	out.Passed, out.FailedAt = x.l.result()
	for _, r := range x.l.rungs {
		out.Steps = append(out.Steps, llmStep(r))
	}
	x.l.mu.Unlock()
	return out
}

// worst is the answers worth a look: failed, empty and slow first, then the slowest good ones.
func (x *LLMLoad) worst(n int) []LLMRequest {
	x.mu.Lock()
	rows := append([]LLMRequest{}, x.requests...)
	x.mu.Unlock()
	rank := map[string]int{"failed": 0, "empty": 1, "slow": 2, "good": 3}
	first := func(r LLMRequest) int64 {
		if r.FirstMs == nil {
			return math.MaxInt64
		}
		return *r.FirstMs
	}
	slices.SortStableFunc(rows, func(a, b LLMRequest) int {
		if d := rank[a.Result] - rank[b.Result]; d != 0 {
			return d
		}
		switch fa, fb := first(a), first(b); {
		case fa > fb:
			return -1
		case fa < fb:
			return 1
		}
		return 0
	})
	return rows[:min(n, len(rows))]
}

func (x *LLMLoad) saveReport() string {
	snap := x.Snapshot()
	snap.Running = false
	x.mu.Lock()
	rows := x.requests
	x.mu.Unlock()
	data, _ := json.MarshalIndent(struct {
		LLMLoadSnapshot
		AllPrompts []string     `json:"allPrompts"`
		Requests   []LLMRequest `json:"requests"`
	}{snap, x.prompts, rows}, "", "  ")
	dir := filepath.Join(x.outputs, "loadtests")
	name := x.startedAt.Format("2006-01-02_150405") + "_llm.json"
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, name), data, 0o644)
	}
	if err != nil {
		log.Printf("could not save LLM load test report: %v", err)
		return ""
	}
	return "loadtests/" + name
}

// ------------------------------------------------------------------- summary

func llmSummary(snap LLMLoadSnapshot, o LLMLoadOptions, errs map[string]int) []string {
	var measured []LLMStepSnapshot
	for _, s := range snap.Steps {
		if s.Requests > 0 {
			measured = append(measured, s)
		}
	}
	if len(measured) == 0 {
		return append([]string{"No answers were measured."}, llmErrorAdvice(errs)...)
	}
	at := func(users int) *LLMStepSnapshot {
		i := slices.IndexFunc(measured, func(s LLMStepSnapshot) bool { return s.Users == users })
		if i < 0 {
			return nil
		}
		return &measured[i]
	}
	people := func(n int) string {
		if n == 1 {
			return "1 person"
		}
		return fmt.Sprintf("%d people", n)
	}
	var out []string
	switch {
	case snap.Passed > 0 && snap.FailedAt > 0:
		out = append(out, fmt.Sprintf("Your LLM kept up with %s asking at once, but not with %d.", people(snap.Passed), snap.FailedAt))
	case snap.Passed > 0:
		out = append(out, fmt.Sprintf("Your LLM kept up at every step, up to %s asking at once. Its limit is higher than this test went.", people(snap.Passed)))
	case snap.FailedAt > 0:
		out = append(out, fmt.Sprintf("Your LLM didn't keep up even with %s asking at once, the lowest step.", people(snap.FailedAt)))
	}
	ref := at(snap.Passed)
	if ref == nil {
		ref = &measured[0]
	}
	if f := ref.FirstMs; f["p50"] > 0 {
		out = append(out, fmt.Sprintf("With %s asking at once, the first word came after %d ms, and 95 in 100 within %d ms (your limit is %g ms). Whole answers took %d ms in the middle and up to %d ms for 95 in 100.",
			people(ref.Users), f["p50"], f["p95"], o.MaxFirstMs, ref.TotalMs["p50"], ref.TotalMs["p95"]))
	}
	if ref.SpeedP50 != nil {
		line := fmt.Sprintf("Each person got about %s tokens a second (the slowest 1 in 10: %s)", trimZero(*ref.SpeedP50), trimZero(*ref.SpeedLow))
		if ref.TokensPerS != nil {
			line += fmt.Sprintf(", and the LLM wrote about %s tokens a second for everyone together", trimZero(*ref.TokensPerS))
		}
		out = append(out, line+". A phone voice speaks about 3 tokens a second, so anything well above that keeps up with speech.")
	}
	if fail := at(snap.FailedAt); fail != nil {
		if len(fail.Reasons) > 0 {
			out = append(out, fmt.Sprintf("With %s: %s.", people(fail.Users), lowerFirst(fail.Reasons[0])))
		}
		if first := measured[0]; first.Users != fail.Users && first.FirstMs["p95"] > 0 && fail.FirstMs["p95"] > 0 {
			line := fmt.Sprintf("From %d to %d at once, 95 in 100 first words went from %d to %d ms", first.Users, fail.Users, first.FirstMs["p95"], fail.FirstMs["p95"])
			if first.SpeedP50 != nil && fail.SpeedP50 != nil {
				line += fmt.Sprintf(", and each person's speed from %s to %s tokens a second", trimZero(*first.SpeedP50), trimZero(*fail.SpeedP50))
			}
			out = append(out, line+".")
			if first.SpeedP50 != nil && fail.SpeedP50 != nil && *fail.SpeedP50 > 0 && first.FirstMs["p95"] > 0 {
				growth := float64(fail.FirstMs["p95"]) / float64(first.FirstMs["p95"])
				drop := *first.SpeedP50 / *fail.SpeedP50
				switch {
				case growth >= 2*drop:
					out = append(out, "Most of the extra wait came before the first word: questions were queuing for the GPU.")
				case drop >= 1.5:
					out = append(out, "Answers were also written more slowly: the GPU was sharing itself between more answers at once.")
				}
			}
		}
	}
	var requests, cut, empty int
	for _, s := range measured {
		requests += s.Requests
		cut += s.Cut
		empty += s.Empty
	}
	if cut > 0 && pctOf(cut, requests) >= 5 {
		out = append(out, fmt.Sprintf("%d of %d answers were cut off at the %d-token limit. Raise “Longest answer” if they should finish.", cut, requests, o.MaxTokens))
	}
	if empty > 0 {
		out = append(out, fmt.Sprintf("%d answers were empty. A thinking model can spend the whole token limit thinking: raise “Longest answer”, or switch its thinking off.", empty))
	}
	out = append(out, llmErrorAdvice(errs)...)
	if snap.FailedAt > 0 {
		out = append(out, fmt.Sprintf("Next: try steps between %d and %d to find the exact limit, and run the final check with at least 300 s per step.", max(snap.Passed, 1), snap.FailedAt))
	} else {
		out = append(out, "Next: add bigger steps to find where it stops keeping up, and use at least 300 s per step for the final check.")
	}
	return out
}

func llmErrorAdvice(errs map[string]int) []string {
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
	if has("http 401", "http 403") {
		out = append(out, "The LLM refused the key (HTTP 401 or 403). Check the key on the Providers page.")
	}
	if has("http 404") {
		out = append(out, "The LLM answered “not found” (HTTP 404). Check the address (it usually ends in /v1) and the model name.")
	}
	if has("http 429") {
		out = append(out, "The LLM turned questions away as too many (HTTP 429), so this measured its rate limit, not its speed.")
	}
	if has("http 5") {
		out = append(out, "The LLM had server errors (HTTP 5xx): it may have run out of memory or crashed under the load. Check its logs.")
	}
	if has("no answer within", "no complete answer within") {
		out = append(out, fmt.Sprintf("Some answers didn't come within %g s: the LLM was too busy to start them.", llmTimeout.Seconds()))
	}
	if has("could not connect", "stopped halfway") {
		out = append(out, "Some questions couldn't reach the LLM, or were cut off. Check the address, and that this PC is allowed in.")
	}
	return out
}

// ------------------------------------------------------------------- HTTP

type llmLoadRequest struct {
	LLM     LLMTarget      `json:"llm"`
	Options LLMLoadOptions `json:"options"`
	Prompts []string       `json:"prompts"`
	Steps   []int          `json:"steps"`
}

func (r *llmLoadRequest) build() (LLMTarget, []string, []int, error) {
	if err := r.Options.validate(); err != nil {
		return r.LLM, nil, nil, err
	}
	t, err := r.LLM.resolve()
	if err != nil {
		return t, nil, nil, err
	}
	if t.Model == "" {
		return t, nil, nil, fmt.Errorf("%s: enter its model name on the Providers page", t.Name)
	}
	prompts := nonBlank(r.Prompts)
	if len(prompts) < 5 {
		return t, nil, nil, errors.New("The LLM load test needs at least 5 questions (llmPrompts in test_cases.json)")
	}
	steps, err := stepList(r.Steps, 1000, "people asking at once")
	return t, prompts, steps, err
}

func (a *App) currentLLM() *LLMLoad { a.loadMu.Lock(); defer a.loadMu.Unlock(); return a.llm }

func (a *App) handleLLMStatus(w http.ResponseWriter, r *http.Request) {
	if x := a.currentLLM(); x != nil {
		writeJSON(w, 200, x.Snapshot())
		return
	}
	writeJSON(w, 200, LLMLoadSnapshot{Steps: []LLMStepSnapshot{}, Summary: []string{}})
}

func (a *App) handleLLMStop(w http.ResponseWriter, r *http.Request) {
	if x := a.currentLLM(); x != nil {
		x.cancel()
	}
	a.handleLLMStatus(w, r)
}

func (a *App) handleLLMWorst(w http.ResponseWriter, r *http.Request) {
	rows := []LLMRequest{}
	if x := a.currentLLM(); x != nil {
		rows = x.worst(300)
	}
	writeJSON(w, 200, map[string]any{"requests": rows})
}

// handleLLMCSV is every request of the last run, for a spreadsheet.
func (a *App) handleLLMCSV(w http.ResponseWriter, r *http.Request) {
	var rows []LLMRequest
	if x := a.currentLLM(); x != nil {
		x.mu.Lock()
		rows = slices.Clone(x.requests)
		x.mu.Unlock()
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="llm-requests.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte("\ufeff"))
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"at", "users", "user", "result", "problem", "firstMs", "totalMs", "tokensIn", "tokensOut", "tokPerS", "cut", "thought", "prompt", "answer"})
	num := func(p *int64) string {
		if p == nil {
			return ""
		}
		return strconv.FormatInt(*p, 10)
	}
	for _, q := range rows {
		speed := ""
		if q.TokPerS != nil {
			speed = trimZero(*q.TokPerS)
		}
		_ = cw.Write([]string{q.At, strconv.Itoa(q.Users), strconv.FormatInt(q.User, 10), q.Result, q.Problem, num(q.FirstMs), num(q.TotalMs),
			strconv.Itoa(q.TokensIn), strconv.Itoa(q.TokensOut), speed, strconv.FormatBool(q.Cut), strconv.FormatBool(q.Thought), q.Prompt, q.Answer})
	}
	cw.Flush()
}

func (a *App) handleLLMStart(w http.ResponseWriter, r *http.Request) {
	var req llmLoadRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "Request body must be JSON"})
		return
	}
	t, prompts, steps, err := req.build()
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	a.loadMu.Lock()
	defer a.loadMu.Unlock()
	if msg := a.busyLocked(); msg != "" {
		writeJSON(w, 409, map[string]any{"error": msg})
		return
	}
	x := newLLMLoad(t, req.Options, prompts, steps, a.outputs)
	a.llm = x
	go x.Run()
	writeJSON(w, 200, x.Snapshot())
}
