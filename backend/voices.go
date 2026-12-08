package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// A simulated call uses one voice from start to finish, as a real one does. New calls take the
// phase's voices in turn, so different calls speak with different voices at the same time.

// simVoice is one voice and the WebSocket URL that opens a call with it.
type simVoice struct{ name, target string }

// callVoices builds the URL for each voice. Without names it keeps the voice already in target.
func callVoices(target, protocol string, names []string) ([]simVoice, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	param := "voice"
	if protocol == "deepgram" {
		param = "model"
	}
	q := u.Query()
	if len(names) == 0 {
		return []simVoice{{q.Get(param), target}}, nil
	}
	var voices []simVoice
	for _, name := range names {
		q.Set(param, name)
		u.RawQuery = q.Encode()
		voices = append(voices, simVoice{name, u.String()})
	}
	return voices, nil
}

// setVoices replaces the single voice from the provider settings. Call it before run.
func (p *SimPhase) setVoices(names []string) error {
	voices, err := callVoices(p.voices[0].target, p.Protocol, names)
	if err != nil {
		return err
	}
	p.voices = voices
	for _, s := range p.steps {
		s.voiceNames = p.voiceNames()
	}
	return nil
}

func (p *SimPhase) voiceNames() []string {
	var names []string
	for _, v := range p.voices {
		names = append(names, v.name)
	}
	return names
}

// pickVoice gives the next new call its voice.
func (p *SimPhase) pickVoice() simVoice {
	return p.voices[(p.nextVoice.Add(1)-1)%int64(len(p.voices))]
}

// ------------------------------------------------------------------- results per voice

type voiceStats struct {
	calls       map[int64]bool // calls with at least one measured line
	callsFailed int
	lines       int
	good        int
	late        int
	gappy       int
	linesFailed int
	first       []int64
	serverFirst []int64
}

type VoiceSnapshot struct {
	Voice         string           `json:"voice"`
	Calls         int              `json:"calls"`
	CallsFailed   int              `json:"callsFailed"`
	Lines         int              `json:"lines"`
	Good          int              `json:"good"`
	Late          int              `json:"late"`
	Gappy         int              `json:"gappy"`
	LinesFailed   int              `json:"linesFailed"`
	FirstMs       map[string]int64 `json:"firstMs"`
	ServerFirstMs map[string]int64 `json:"serverFirstMs"`
}

func (s *simStep) voice(name string) *voiceStats {
	if s.voices == nil {
		s.voices = map[string]*voiceStats{}
	}
	v := s.voices[name]
	if v == nil {
		v = &voiceStats{calls: map[int64]bool{}}
		s.voices[name] = v
	}
	return v
}

// addVoiceLine counts a line that addLine has already judged.
func (s *simStep) addVoiceLine(name string, callID int64, r lineResult, good bool, o SimOptions) {
	v := s.voice(name)
	v.calls[callID] = true
	v.lines++
	if good {
		v.good++
	}
	if r.late(o) {
		v.late++
	}
	if r.gaps > 0 {
		v.gappy++
	}
	if r.err != "" {
		v.linesFailed++
	}
	if r.started {
		v.first = append(v.first, r.first.Milliseconds())
	}
	if r.serverFirst >= 0 {
		v.serverFirst = append(v.serverFirst, r.serverFirst)
	}
}

// missingVoices lists the voices a step should have measured but didn't. Steps with fewer than two
// calls per voice are too small to promise that every voice gets a turn, so they are not judged.
func (s *simStep) missingVoices() []string {
	if len(s.voiceNames) < 2 || s.calls < 2*len(s.voiceNames) {
		return nil
	}
	var missing []string
	for _, name := range s.voiceNames {
		if v := s.voices[name]; v == nil || v.lines == 0 {
			missing = append(missing, name)
		}
	}
	return missing
}

// voiceSnapshots has an entry for every voice in the run, including those not used yet.
func (s *simStep) voiceSnapshots() []VoiceSnapshot {
	out := []VoiceSnapshot{}
	for _, name := range s.voiceNames {
		v := s.voices[name]
		if v == nil {
			v = &voiceStats{}
		}
		out = append(out, VoiceSnapshot{Voice: name, Calls: len(v.calls), CallsFailed: v.callsFailed, Lines: v.lines,
			Good: v.good, Late: v.late, Gappy: v.gappy, LinesFailed: v.linesFailed,
			FirstMs: percentiles(v.first), ServerFirstMs: percentiles(v.serverFirst)})
	}
	return out
}

// ------------------------------------------------------------------- check before a run

// checkVoices compares the chosen voices with the server's own list (GET /v1/voices). The server may
// quietly replace a name it doesn't know, which would make the results wrong, so a missing voice is an
// error. If the list can't be read, the run can still go ahead and voiceNote says it wasn't checked.
func (p *SimPhase) checkVoices(ctx context.Context) error {
	list, err := p.restURL("/v1/voices")
	if err != nil {
		return err
	}
	headers := map[string]string{}
	for k := range p.header {
		headers[k] = p.header.Get(k)
	}
	raw, _, _, err := httpDo(ctx, http.MethodGet, list, headers, nil, 10*time.Second, p.Config.Insecure)
	if err != nil {
		p.voiceNote = "Could not check the voices with the server: " + err.Error()
		return nil
	}
	known := voiceIDs(raw)
	var missing []string
	for _, v := range p.voices {
		if !known[strings.ToLower(v.name)] {
			missing = append(missing, v.name)
		}
	}
	switch {
	case len(missing) == len(p.voices): // more likely a reply we can't read than every name being wrong
		p.voiceNote = "Could not check the voices: none of them were found in the server's voice list"
	case len(missing) > 0:
		return fmt.Errorf("%s doesn't list these voices: %s", providerNames[p.Provider], strings.Join(missing, ", "))
	}
	return nil
}

// restURL is an HTTP address on the server that the calls connect to.
func (p *SimPhase) restURL(path string) (string, error) {
	u, err := url.Parse(p.voices[0].target)
	if err != nil {
		return "", err
	}
	u.Scheme = strings.Replace(u.Scheme, "ws", "http", 1)
	u.Path = u.Path[:strings.LastIndex(u.Path, "/v1/")] + path
	u.RawQuery = ""
	return u.String(), nil
}

// voiceIDs reads the names out of a voice list: an array, or an object holding one under "voices" or
// "data", made of plain names or of objects with an id or name. Names are lower case.
func voiceIDs(raw []byte) map[string]bool {
	ids := map[string]bool{}
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return ids
	}
	if m, ok := doc.(map[string]any); ok {
		doc = m["voices"]
		if doc == nil {
			doc = m["data"]
		}
	}
	switch list := doc.(type) {
	case map[string]any: // {"voices": {"sarah": {...}}}
		for name := range list {
			ids[strings.ToLower(name)] = true
		}
	case []any:
		for _, item := range list {
			switch v := item.(type) {
			case string:
				ids[strings.ToLower(v)] = true
			case map[string]any:
				for _, k := range []string{"id", "voice_id", "voice", "name"} {
					if name, ok := v[k].(string); ok {
						ids[strings.ToLower(name)] = true
					}
				}
			}
		}
	}
	return ids
}
