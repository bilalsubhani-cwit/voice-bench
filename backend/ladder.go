package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// A ladder raises the number of users (people asking an LLM, or calls) step by step, and holds each step
// for a while to measure it. Work counts in the step it began in; a step ends once its last work is done.
// The LLM load test and the LLM call simulation share it.

type rung[S any] struct {
	users       int
	status      string // waiting, ramping, measuring, finishing, passed, failed, stopped, skipped
	reasons     []string
	start, end  time.Time
	rampStart   time.Time
	pending     int
	openSum     float64
	openSamples int
	errors      map[string]int
	stats       S
}

func (r *rung[S]) addError(msg string) {
	if len(msg) > 200 {
		msg = msg[:200]
	}
	r.errors[msg]++
}

func (r *rung[S]) measuredS() float64 {
	if r.start.IsZero() {
		return 0
	}
	end := r.end
	if end.IsZero() {
		end = time.Now()
	}
	return end.Sub(r.start).Seconds()
}

func (r *rung[S]) openAvg() float64 {
	if r.openSamples == 0 {
		return 0
	}
	return *round1(r.openSum / float64(r.openSamples))
}

type ladder[S any] struct {
	label            string // for the log
	rampS, holdS     float64
	finishS          float64 // how long a step's last work may take, for the time left
	stopOnFail       bool
	open             atomic.Int64 // users busy right now
	wg               sync.WaitGroup
	mu               sync.Mutex
	status           string // waiting, running, done, stopped, skipped
	rungs            []*rung[S]
	current, watched *rung[S] // being measured; the same until its last work is done
	verdict          func(*rung[S]) (bool, []string)
	window           func(r *rung[S], start bool) // the measuring starts or ends; under the lock
}

// stepList checks the numbers of users typed for the steps.
func stepList(steps []int, most int, what string) ([]int, error) {
	if len(steps) == 0 || len(steps) > 20 {
		return nil, fmt.Errorf("Enter 1-20 numbers of %s, e.g. 5, 10, 25", what)
	}
	out := slices.Clone(steps)
	slices.Sort(out)
	out = slices.Compact(out)
	for _, n := range out {
		if n < 1 || n > most {
			return nil, fmt.Errorf("Each number of %s must be 1-%d", what, most)
		}
	}
	return out, nil
}

func newLadder[S any](label string, users []int, rampS, holdS, finishS float64, stopOnFail bool, newStats func() S) *ladder[S] {
	l := &ladder[S]{label: label, rampS: rampS, holdS: holdS, finishS: finishS, stopOnFail: stopOnFail, status: "waiting"}
	for _, n := range users {
		l.rungs = append(l.rungs, &rung[S]{users: n, status: "waiting", errors: map[string]int{}, stats: newStats()})
	}
	return l
}

// begin counts new work in the step being measured, if any. Pass what it returns to finish.
func (l *ladder[S]) begin() *rung[S] {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.current != nil {
		l.current.pending++
	}
	return l.current
}

// finish ends work begun with begin; record, if given, counts it.
func (l *ladder[S]) finish(r *rung[S], record func(*rung[S])) {
	if r == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	r.pending--
	if record != nil {
		record(r)
	}
}

// noteError counts an error in the step being measured, if any.
func (l *ladder[S]) noteError(msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.watched; r != nil {
		r.addError(msg)
	}
}

// run climbs the steps. slot is one user, busy until ctx ends.
func (l *ladder[S]) run(parent context.Context, slot func(ctx context.Context)) {
	ctx, cancel := context.WithCancel(parent)
	l.mu.Lock()
	l.status = "running"
	l.mu.Unlock()
	users, failed := 0, false
	for _, r := range l.rungs {
		if failed && l.stopOnFail {
			l.mu.Lock()
			r.status = "skipped"
			l.mu.Unlock()
			continue
		}
		log.Printf("%s: %d at once", l.label, r.users)
		l.mu.Lock()
		r.status, r.rampStart = "ramping", time.Now()
		l.mu.Unlock()
		gap := seconds(l.rampS / float64(max(r.users-users, 1)))
		for ; users < r.users && ctx.Err() == nil; users++ {
			l.wg.Add(1)
			go func() { defer l.wg.Done(); slot(ctx) }()
			sleepCtx(ctx, gap)
		}

		l.mu.Lock()
		r.status, r.start, l.current, l.watched = "measuring", time.Now(), r, r
		if l.window != nil {
			l.window(r, true)
		}
		l.mu.Unlock()
		for end := r.start.Add(seconds(l.holdS)); time.Now().Before(end); {
			if !sleepCtx(ctx, min(250*time.Millisecond, time.Until(end))) {
				break
			}
			open := l.open.Load()
			l.mu.Lock()
			r.openSum += float64(open)
			r.openSamples++
			l.mu.Unlock()
		}

		l.mu.Lock()
		r.status, r.end, l.current = "finishing", time.Now(), nil
		if l.window != nil {
			l.window(r, false)
		}
		l.mu.Unlock()
		for ctx.Err() == nil {
			l.mu.Lock()
			pending := r.pending
			l.mu.Unlock()
			if pending <= 0 {
				break
			}
			sleepCtx(ctx, 50*time.Millisecond)
		}

		l.mu.Lock()
		l.watched = nil
		if ctx.Err() != nil {
			r.status = "stopped"
		} else if ok, why := l.verdict(r); ok {
			r.status = "passed"
		} else {
			r.status, r.reasons, failed = "failed", why, true
		}
		status := r.status
		l.mu.Unlock()
		log.Printf("%s: %d at once %s", l.label, r.users, status)
		if ctx.Err() != nil {
			break
		}
	}
	cancel()
	l.wg.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.status = "done"
	if parent.Err() != nil {
		l.status = "stopped"
	}
	for _, r := range l.rungs {
		if r.status == "waiting" {
			r.status = "skipped"
		}
	}
}

// skip marks a ladder that never ran.
func (l *ladder[S]) skip() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.status = "skipped"
	for _, r := range l.rungs {
		r.status = "skipped"
	}
}

// result is the highest step that passed before the first that failed. The caller holds the lock.
func (l *ladder[S]) result() (passed, failedAt int) {
	for _, r := range l.rungs {
		if r.status == "passed" && failedAt == 0 {
			passed = r.users
		}
		if r.status == "failed" && failedAt == 0 {
			failedAt = r.users
		}
	}
	return passed, failedAt
}

// left is how long a step still needs. The caller holds the lock.
func (l *ladder[S]) left(r *rung[S], now time.Time) float64 {
	since := func(t time.Time) float64 { return max(now.Sub(t).Seconds(), 0) }
	switch r.status {
	case "waiting":
		return l.rampS + l.holdS + l.finishS
	case "ramping":
		return max(l.rampS-since(r.rampStart), 0) + l.holdS + l.finishS
	case "measuring":
		return max(l.holdS-since(r.start), 0) + l.finishS
	case "finishing":
		return max(l.finishS-since(r.end), 0)
	}
	return 0
}

func (l *ladder[S]) timeLeft(now time.Time) *TimeLeft {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out TimeLeft
	failed := false
	for i, r := range l.rungs {
		waiting := r.status == "waiting"
		if waiting && failed && l.stopOnFail {
			continue
		}
		failed = failed || r.status == "failed"
		left := l.left(r, now)
		out.TotalS += left
		if !waiting {
			out.StepS += left
		} else if i > 0 && l.stopOnFail {
			out.UpTo = true
		}
	}
	out.TotalS, out.StepS = *round1(out.TotalS), *round1(out.StepS)
	return &out
}

// ladderErrors is every error of every step, counted.
func ladderErrors[S any](l *ladder[S]) map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]int{}
	for _, r := range l.rungs {
		for msg, n := range r.errors {
			out[msg] += n
		}
	}
	return out
}

// pctOf is part as a percentage of whole, to one decimal.
func pctOf(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return 100 * float64(part) / float64(whole)
}
