package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

var tenVoices = []string{"sarah", "hannah", "nora", "riley", "skye", "grant", "michael", "finn", "adam", "george"}

// voicePhase is a phase that uses the given voices against handler.
func voicePhase(t *testing.T, h http.Handler, protocol string, voices []string, steps []int, o SimOptions) *SimPhase {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	p, err := newSimPhase("chatterbox", protocol, ProviderConfig{URL: srv.URL + "/v1/audio/speech", APIKey: "secret",
		BodyTemplate: `{"input":"{{text}}","voice":"hannah"}`}, []string{"Hi."}, []string{"One.", "Two."}, steps, o)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.setVoices(voices); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEachCallKeepsOneVoice(t *testing.T) {
	for protocol, param := range map[string]string{"sessions": "voice", "deepgram": "model"} {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()
			f := &fakeTTS{firstDelay: 30 * time.Millisecond, chunks: []int{2000}}
			o := testOptions()
			o.MaxWaitMs, o.StopOnFail = 1, false // every line is late, so every line is traced
			p := voicePhase(t, f, protocol, tenVoices, []int{1, 20}, o)
			p.run(context.Background())

			// The server saw the voices in turn, one per connection, and nothing that changes a voice mid-call.
			asked := map[string]int{}
			for _, path := range f.paths {
				u, _ := url.Parse(path)
				if got := u.Query()[param]; len(got) != 1 {
					t.Fatalf("a connection needs exactly one voice: %s", path)
				}
				asked[u.Query().Get(param)]++
			}
			lo, hi := len(f.paths), 0
			for _, v := range tenVoices {
				lo, hi = min(lo, asked[v]), max(hi, asked[v])
			}
			if len(asked) != 10 || hi-lo > 1 {
				t.Errorf("voices should be shared out evenly: %v", asked)
			}
			for _, typ := range f.received {
				if !slices.Contains([]string{"speak", "flush", "cancel", "close"}, strings.ToLower(typ)) {
					t.Errorf("unexpected message %q", typ)
				}
			}

			voiceOf, linesOf := map[int64]string{}, map[int64]int{}
			for _, step := range p.steps {
				for _, tr := range step.trace {
					if v, ok := voiceOf[tr.Call]; ok && v != tr.Voice {
						t.Errorf("call %d changed from %s to %s", tr.Call, v, tr.Voice)
					}
					voiceOf[tr.Call] = tr.Voice
					linesOf[tr.Call]++
				}
			}
			several := 0
			for _, n := range linesOf {
				if n > 1 {
					several++
				}
			}
			if several < 10 {
				t.Errorf("only %d calls spoke more than one line, too few to show that voices don't change", several)
			}

			// The figures per voice add up to the step's own.
			s := p.snapshot()
			for _, st := range s.Steps {
				var lines, good, late, calls int
				for _, v := range st.Voices {
					lines, good, late, calls = lines+v.Lines, good+v.Good, late+v.Late, calls+v.Calls
				}
				if len(st.Voices) != 10 || lines != st.Lines || good != st.Good || late != st.Late || calls != st.CallsHeard || lines == 0 {
					t.Errorf("%d calls: voices don't add up: %+v", st.Calls, st)
				}
			}
			for _, v := range s.Steps[1].Voices {
				if v.Lines == 0 || v.FirstMs["p50"] < 30 {
					t.Errorf("no results for %s: %+v", v.Voice, v)
				}
			}
			if strings.Contains(fmt.Sprint(s.Steps[1].Reasons), "No lines were measured") || !slices.Equal(s.Voices, tenVoices) {
				t.Errorf("all 10 voices were used: %v, %v", s.Voices, s.Steps[1].Reasons)
			}
		})
	}
}

func TestWithoutVoicesTheSettingsVoiceIsUsed(t *testing.T) {
	p, err := newSimPhase("chatterbox", "sessions", ProviderConfig{URL: "http://h", BodyTemplate: `{"voice":"nora"}`},
		[]string{"Hi."}, []string{"One."}, []int{100}, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if a, b := p.pickVoice(), p.pickVoice(); a != b || a.name != "nora" || !strings.Contains(a.target, "voice=nora") {
		t.Errorf("got %+v then %+v", a, b)
	}
}

func TestRefusedVoiceIsBlamedOnThatVoice(t *testing.T) {
	t.Parallel()
	f := &fakeTTS{firstDelay: 10 * time.Millisecond, chunks: []int{2000}}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("voice") == "bad" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.ServeHTTP(w, r)
	})
	p := voicePhase(t, h, "sessions", []string{"good", "bad"}, []int{4}, testOptions())
	p.run(context.Background())
	st := p.snapshot().Steps[0]
	good, bad := st.Voices[0], st.Voices[1]
	if good.CallsFailed != 0 || good.Lines == 0 || bad.CallsFailed == 0 || bad.CallsFailed != st.CallsFailed || bad.Lines != 0 {
		t.Errorf("good %+v, bad %+v", good, bad)
	}
	if st.Status != "failed" || !strings.Contains(fmt.Sprint(st.Reasons), "No lines were measured for 1 of 2 voices: bad") {
		t.Errorf("a voice without results must fail the step: %s %v", st.Status, st.Reasons)
	}
}

func TestSmallStepsNeedNotUseEveryVoice(t *testing.T) {
	for calls, want := range map[int]int{1: 0, 10: 0, 19: 0, 20: 9, 25: 9} {
		s := &simStep{calls: calls, voiceNames: tenVoices}
		s.addVoiceLine("sarah", 1, lineResult{}, true, testOptions())
		if got := s.missingVoices(); len(got) != want {
			t.Errorf("%d calls: %d voices missing, want %d (%v)", calls, len(got), want, got)
		}
	}
}

func TestVoicesInARequest(t *testing.T) {
	build := func(provider string, single bool, voices ...string) []string {
		t.Helper()
		o := SimOptions{MinCallS: 30, MaxCallS: 60, TalkPct: 70, MaxWaitMs: 500, GoodPct: 95, HoldS: 180, SingleCall: single}
		var lines []string
		for i := range 110 {
			lines = append(lines, fmt.Sprintf("Line %d.", i))
		}
		b, _ := json.Marshal(map[string]any{"options": o, "phases": []any{map[string]any{"provider": provider, "protocol": "sessions",
			"config":  map[string]any{"url": "http://x", "apiKey": "k", "model": "aura", "bodyTemplate": `{"voice":"hannah"}`},
			"openers": []string{"Hi."}, "lines": lines, "steps": []int{25}, "voices": voices}}})
		var r simRequest
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		phases, err := r.build()
		if err != nil {
			t.Fatal(err)
		}
		if phases[0].checkFirst != (len(phases[0].voices) > 1) {
			t.Errorf("only chosen voices should be checked with the server")
		}
		return phases[0].voiceNames()
	}
	if got := build("chatterbox", false, "sarah", " finn ", "sarah", ""); !slices.Equal(got, []string{"sarah", "finn"}) {
		t.Errorf("chosen voices: %v", got)
	}
	if got := build("chatterbox", false); !slices.Equal(got, []string{"hannah"}) {
		t.Errorf("no voices chosen: %v", got)
	}
	if got := build("chatterbox", true, "sarah", "finn"); !slices.Equal(got, []string{"hannah"}) {
		t.Errorf("the one-call check is a single call, so it has a single voice: %v", got)
	}
	if got := build("deepgram", false, "sarah", "finn"); !slices.Equal(got, []string{"aura"}) {
		t.Errorf("Chatterbox voices must not be sent to Deepgram: %v", got)
	}
}

func TestVoicesAreCheckedWithTheServer(t *testing.T) {
	for _, c := range []struct {
		name, reply string
		status      int
		wantErr     string
		wantNote    bool
	}{
		{"objects", `{"voices":[{"id":"sarah","gender":"female"},{"id":"finn"}],"default":"sarah"}`, 200, "", false},
		{"names", `["Sarah","Finn"]`, 200, "", false},
		{"data list", `{"data":[{"name":"sarah"},{"name":"finn"}]}`, 200, "", false},
		{"map", `{"voices":{"sarah":{},"finn":{}}}`, 200, "", false},
		{"one missing", `{"voices":[{"id":"sarah"}]}`, 200, "doesn't list these voices: finn", false},
		{"unknown format", `{"items":[{"id":"sarah"},{"id":"finn"}]}`, 200, "", true},
		{"not JSON", `hello`, 200, "", true},
		{"refused", `{"error":"no"}`, 401, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var asked, auth string
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked, auth = r.Method+" "+r.URL.String(), r.Header.Get("Authorization")
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.reply)
			})
			for _, protocol := range []string{"sessions", "deepgram"} {
				p := voicePhase(t, h, protocol, []string{"sarah", "finn"}, []int{1}, testOptions())
				err := p.checkVoices(context.Background())
				if asked != "GET /v1/voices" || auth != "Bearer secret" { // the key goes in the header, never the URL
					t.Errorf("asked %q with %q", asked, auth)
				}
				if c.wantErr == "" && err != nil || c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
					t.Errorf("error = %v, want %q", err, c.wantErr)
				}
				if (p.snapshot().VoiceNote != "") != c.wantNote {
					t.Errorf("note = %q", p.snapshot().VoiceNote)
				}
			}
		})
	}
}
