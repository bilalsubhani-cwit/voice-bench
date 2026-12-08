package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// LoadPhase sends Total requests to one provider at RPS requests per second.
// Requests are not throttled by responses: at 500 rps, 500 requests are in flight after one second.
type LoadPhase struct {
	Provider string
	Config   ProviderConfig
	Texts    []string
	RPS      float64
	Total    int

	mu          sync.Mutex
	status      string
	sent, done  int
	ok          int
	inflight    int
	maxInflight int
	bytes       int64
	ttfb        []int64
	latency     []int64
	errors      map[string]int
	start       time.Time
	dispatched  time.Time
	end         time.Time
}

func newLoadPhase(provider string, cfg ProviderConfig, texts []string, rps float64, total int) *LoadPhase {
	return &LoadPhase{Provider: provider, Config: cfg, Texts: texts, RPS: rps, Total: total,
		status: "waiting", errors: map[string]int{}}
}

func (p *LoadPhase) one(i int) {
	p.mu.Lock()
	p.inflight++
	if p.inflight > p.maxInflight {
		p.maxInflight = p.inflight
	}
	p.mu.Unlock()

	begin := time.Now()
	res, err := synthesize(context.Background(), p.Provider, p.Config, p.Texts[i%len(p.Texts)])
	ms := time.Since(begin).Milliseconds()

	p.mu.Lock()
	defer p.mu.Unlock()
	p.inflight--
	p.done++
	if err != nil {
		msg := err.Error()
		var pe *ProviderError
		if errors.As(err, &pe) && pe.Upstream > 0 {
			detail := strings.TrimSpace(pe.Detail)
			if len(detail) > 150 {
				detail = detail[:150]
			}
			if detail == "" {
				detail = pe.Msg
			}
			msg = fmt.Sprintf("HTTP %d: %s", pe.Upstream, detail)
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		p.errors[msg]++
		return
	}
	p.ok++
	p.ttfb = append(p.ttfb, res.TTFBMs)
	p.latency = append(p.latency, ms)
	p.bytes += int64(len(res.Audio))
}

func (p *LoadPhase) run(stop <-chan struct{}) {
	name := providerNames[p.Provider]
	log.Printf("load test: %s: %d requests at %g req/s", name, p.Total, p.RPS)
	p.mu.Lock()
	p.status, p.start = "running", time.Now()
	p.mu.Unlock()

	var wg sync.WaitGroup
	stopped := false
dispatch:
	for i := 0; i < p.Total; i++ {
		due := p.start.Add(time.Duration(float64(i) / p.RPS * float64(time.Second)))
		if wait := time.Until(due); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-stop:
				timer.Stop()
				stopped = true
				break dispatch
			case <-timer.C:
			}
		}
		select {
		case <-stop:
			stopped = true
			break dispatch
		default:
		}
		wg.Add(1)
		go func(i int) { defer wg.Done(); p.one(i) }(i)
		p.mu.Lock()
		p.sent++
		p.mu.Unlock()
	}
	p.mu.Lock()
	p.dispatched, p.status = time.Now(), "finishing"
	p.mu.Unlock()

	wg.Wait() // every in-flight request has answered

	p.mu.Lock()
	p.end = time.Now()
	p.status = "done"
	if stopped {
		p.status = "stopped"
	}
	p.mu.Unlock()
	s := p.snapshot()
	log.Printf("load test: %s: %d/%d ok, peak %d in flight, p50 %v ms", name, s.OK, s.Sent, s.MaxInflight, s.LatencyMs["p50"])
}

type PhaseSnapshot struct {
	Provider    string           `json:"provider"`
	Name        string           `json:"name"`
	Status      string           `json:"status"`
	RPS         float64          `json:"rps"`
	Total       int              `json:"total"`
	Sent        int              `json:"sent"`
	Done        int              `json:"done"`
	OK          int              `json:"ok"`
	Failed      int              `json:"failed"`
	Inflight    int              `json:"inflight"`
	MaxInflight int              `json:"maxInflight"`
	ElapsedS    float64          `json:"elapsedS"`
	SendRate    *float64         `json:"sendRate"`
	Throughput  *float64         `json:"throughput"`
	TTFBMs      map[string]int64 `json:"ttfbMs"`
	LatencyMs   map[string]int64 `json:"latencyMs"`
	Bytes       int64            `json:"bytes"`
	Errors      [][2]any         `json:"errors"`
}

func round1(v float64) *float64 { r := math.Round(v*10) / 10; return &r }

func percentiles(values []int64) map[string]int64 {
	out := map[string]int64{}
	if len(values) == 0 {
		return out
	}
	s := append([]int64(nil), values...)
	sort.Slice(s, func(a, b int) bool { return s[a] < s[b] })
	pick := func(q float64) int64 { return s[int(math.Round(q*float64(len(s)-1)))] }
	var sum int64
	for _, v := range s {
		sum += v
	}
	out["p50"], out["p90"], out["p99"] = pick(0.5), pick(0.9), pick(0.99)
	out["max"], out["avg"] = s[len(s)-1], int64(math.Round(float64(sum)/float64(len(s))))
	return out
}

func (p *LoadPhase) snapshot() PhaseSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	var elapsed, dispatch float64
	if !p.start.IsZero() {
		end, disp := now, now
		if !p.end.IsZero() {
			end = p.end
		}
		if !p.dispatched.IsZero() {
			disp = p.dispatched
		}
		elapsed, dispatch = end.Sub(p.start).Seconds(), disp.Sub(p.start).Seconds()
	}
	s := PhaseSnapshot{
		Provider: p.Provider, Name: providerNames[p.Provider], Status: p.status, RPS: p.RPS, Total: p.Total,
		Sent: p.sent, Done: p.done, OK: p.ok, Failed: p.done - p.ok, Inflight: p.inflight,
		MaxInflight: p.maxInflight, Bytes: p.bytes,
		TTFBMs: percentiles(p.ttfb), LatencyMs: percentiles(p.latency), Errors: [][2]any{},
	}
	s.ElapsedS = math.Round(elapsed*100) / 100
	// n requests at r/s span (n-1)/r seconds, so measure the gaps between sends
	if p.sent > 1 && dispatch > 0.001 {
		s.SendRate = round1(float64(p.sent-1) / dispatch)
	}
	if elapsed > 0.2 {
		s.Throughput = round1(float64(p.ok) / elapsed)
	}
	type kv struct {
		msg string
		n   int
	}
	var errs []kv
	for m, n := range p.errors {
		errs = append(errs, kv{m, n})
	}
	sort.Slice(errs, func(a, b int) bool {
		return errs[a].n > errs[b].n || errs[a].n == errs[b].n && errs[a].msg < errs[b].msg
	})
	for i, e := range errs {
		if i == 8 {
			break
		}
		s.Errors = append(s.Errors, [2]any{e.msg, e.n})
	}
	return s
}

// LoadTest runs phases strictly one after another; a phase starts once the previous one has fully finished.
type LoadTest struct {
	phases     []*LoadPhase
	stop       chan struct{}
	stopOnce   sync.Once
	startedAt  time.Time
	outputs    string
	mu         sync.Mutex
	running    bool
	finishedAt time.Time
	report     string
}

type LoadSnapshot struct {
	Running    bool             `json:"running"`
	Stopping   bool             `json:"stopping"`
	StartedAt  string           `json:"startedAt,omitempty"`
	FinishedAt *string          `json:"finishedAt"`
	Report     *string          `json:"report"`
	Phases     []PhaseSnapshot  `json:"phases"`
	Settings   []map[string]any `json:"settings,omitempty"`
}

func newLoadTest(phases []*LoadPhase, outputs string) *LoadTest {
	return &LoadTest{phases: phases, stop: make(chan struct{}), startedAt: time.Now(), outputs: outputs, running: true}
}

func (t *LoadTest) Stop() { t.stopOnce.Do(func() { close(t.stop) }) }

func (t *LoadTest) stopping() bool {
	select {
	case <-t.stop:
		return true
	default:
		return false
	}
}

func (t *LoadTest) Run() {
	for _, p := range t.phases {
		if t.stopping() {
			p.mu.Lock()
			p.status = "skipped"
			p.mu.Unlock()
			continue
		}
		p.run(t.stop)
	}
	t.mu.Lock()
	t.finishedAt = time.Now()
	t.mu.Unlock()
	report := t.saveReport()
	t.mu.Lock()
	t.report, t.running = report, false
	t.mu.Unlock()
}

func (t *LoadTest) Running() bool { t.mu.Lock(); defer t.mu.Unlock(); return t.running }

func (t *LoadTest) Snapshot() LoadSnapshot {
	t.mu.Lock()
	s := LoadSnapshot{Running: t.running, StartedAt: t.startedAt.Format("2006-01-02T15:04:05")}
	if !t.finishedAt.IsZero() {
		f := t.finishedAt.Format("2006-01-02T15:04:05")
		s.FinishedAt = &f
	}
	if t.report != "" {
		r := t.report
		s.Report = &r
	}
	t.mu.Unlock()
	s.Stopping = s.Running && t.stopping()
	for _, p := range t.phases {
		s.Phases = append(s.Phases, p.snapshot())
	}
	return s
}

func (t *LoadTest) saveReport() string {
	s := t.Snapshot()
	s.Running = false
	for _, p := range t.phases { // never write API keys to disk
		u := p.Config.URL
		if u == "" {
			u = "(.env or default)"
		}
		s.Settings = append(s.Settings, map[string]any{"provider": p.Provider, "rps": p.RPS, "total": p.Total,
			"distinctTexts": len(p.Texts), "url": u, "model": p.Config.Model})
	}
	dir := filepath.Join(t.outputs, "loadtests")
	name := t.startedAt.Format("2006-01-02_150405") + ".json"
	data, _ := json.MarshalIndent(s, "", "  ")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("could not save load-test report: %v", err)
		return ""
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		log.Printf("could not save load-test report: %v", err)
		return ""
	}
	return "loadtests/" + name
}
