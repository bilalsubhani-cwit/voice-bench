package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// Caller lines for the STT simulation. Each is spoken once by a TTS voice, put through a phone line and
// saved under outputs/stt_clips/, so later runs reuse it and every run hears exactly the same audio.

const clipVersion = "1" // change it when the way clips are made changes, so old ones aren't reused

type sttClip struct {
	text  string
	voice string
	pcm8  []int16 // 8 kHz, after the phone line, trimmed: its end is when the caller stopped
}

func (c *sttClip) durationS() float64 { return float64(len(c.pcm8)) / phoneRate }

// CallerVoice says who speaks the caller's lines.
type CallerVoice struct {
	Provider string         `json:"provider"` // deepgram or chatterbox
	Config   ProviderConfig `json:"config"`
	Voices   []string       `json:"voices"` // taken in turn: Chatterbox voices or Deepgram models
}

// clipVoiceConfig is cfg with the voice set: Deepgram's model, or "voice" in Chatterbox's request body.
func clipVoiceConfig(provider string, cfg ProviderConfig, voice string) (ProviderConfig, error) {
	if provider == "deepgram" {
		cfg.Format = "wav"
		if voice != "" {
			cfg.Model = voice
		}
		return cfg, nil
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(firstNonEmpty(cfg.BodyTemplate, `{"input": "{{text}}"}`)), &body); err != nil {
		return cfg, fmt.Errorf("the Chatterbox request body on the Providers page is not valid JSON: %v", err)
	}
	if voice != "" {
		body["voice"] = voice
	}
	body["response_format"] = "wav" // the clips are read as WAV
	b, _ := json.Marshal(body)
	cfg.BodyTemplate = string(b)
	return cfg, nil
}

// clipFile is where a clip is kept. The name is a hash, so it gives nothing away and changes with the
// text, the voice and the server.
func clipFile(dir, provider, host, voice, text string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{clipVersion, provider, host, voice, text}, "\n")))
	return filepath.Join(dir, hex.EncodeToString(sum[:10])+".wav")
}

func serverHost(provider string, cfg ProviderConfig) string {
	raw := firstNonEmpty(cfg.URL, env(envPrefixes[provider]+"_URL"))
	if provider == "deepgram" {
		raw = firstNonEmpty(raw, deepgramDefaultURL)
	}
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return raw
}

// makeClips returns one clip per line, making the ones that aren't saved yet. progress is called after
// each one.
func makeClips(ctx context.Context, dir string, v CallerVoice, lines []string, progress func(done int)) ([]*sttClip, error) {
	if _, ok := providerNames[v.Provider]; !ok {
		return nil, fmt.Errorf("unknown caller voice provider '%s'", v.Provider)
	}
	voices := nonBlank(v.Voices)
	if len(voices) == 0 {
		voices = []string{""} // the voice on the Providers page
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	host := serverHost(v.Provider, v.Config)
	clips := make([]*sttClip, len(lines))
	var done atomic.Int64
	var firstErr error
	var errOnce sync.Once
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	work := make(chan int)
	var wg sync.WaitGroup
	for range 4 { // a few at a time, so the TTS server isn't loaded while it may be under test elsewhere
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				voice := voices[i%len(voices)]
				clip, err := makeClip(ctx, dir, host, v, voice, lines[i])
				if err != nil {
					errOnce.Do(func() { firstErr = fmt.Errorf("caller line %d (%q): %w", i+1, short(lines[i], 40), err); cancel() })
					continue
				}
				clips[i] = clip
				progress(int(done.Add(1)))
			}
		}()
	}
	for i := range lines {
		select {
		case work <- i:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(work)
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return clips, nil
}

func makeClip(ctx context.Context, dir, host string, v CallerVoice, voice, text string) (*sttClip, error) {
	path := clipFile(dir, v.Provider, host, voice, text)
	if b, err := os.ReadFile(path); err == nil {
		if pcm, rate, err := readWAV(b); err == nil && rate == phoneRate && len(pcm) > 0 {
			return &sttClip{text: text, voice: voice, pcm8: pcm}, nil
		}
	}
	cfg, err := clipVoiceConfig(v.Provider, v.Config, voice)
	if err != nil {
		return nil, err
	}
	res, err := synthesize(ctx, v.Provider, cfg, text)
	if err != nil {
		return nil, err
	}
	if res.Ext != "wav" {
		return nil, fmt.Errorf("the voice sent %s audio, but the STT simulation needs WAV", firstNonEmpty(res.Ext, "unknown"))
	}
	pcm, rate, err := readWAV(res.Audio)
	if err != nil {
		return nil, err
	}
	speech := trimQuiet(phoneLine(pcm, rate), phoneRate)
	if len(speech) < phoneRate/5 {
		return nil, fmt.Errorf("the voice sent almost no speech")
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, pcmToWAV(pcmBytes(speech), phoneRate), 0o644); err == nil {
		_ = os.Rename(tmp, path)
	}
	return &sttClip{text: text, voice: voice, pcm8: speech}, nil
}

func short(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
