package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	deepgramDefaultURL   = "https://api.deepgram.com/v1/speak"
	deepgramDefaultModel = "aura-2-thalia-en"
	defaultTimeout       = 120 * time.Second
)

// Provider ids must match PROVIDERS in frontend/src/providers.ts.
var providerNames = map[string]string{"deepgram": "Deepgram", "chatterbox": "Chatterbox Nano"}

// .env prefixes: <PREFIX>_URL and <PREFIX>_API_KEY.
var envPrefixes = map[string]string{"deepgram": "DEEPGRAM", "chatterbox": "CHATTERBOX"}

// Keys that commonly hold the audio when a self-hosted server answers with JSON.
var audioJSONKeys = []string{"audio", "audio_base64", "audioContent", "audio_content", "audio_data",
	"audio_url", "wav", "b64_json", "data", "url", "content", "result", "output"}

var audioExt = map[string]string{
	"audio/mpeg": "mp3", "audio/mp3": "mp3", "audio/wav": "wav", "audio/x-wav": "wav", "audio/wave": "wav",
	"audio/ogg": "ogg", "audio/opus": "ogg", "audio/flac": "flac", "audio/aac": "aac", "audio/mp4": "m4a",
	"audio/webm": "webm",
}

// ProviderConfig is what the browser sends for one provider (numbers arrive as strings from form inputs).
type ProviderConfig struct {
	URL          string `json:"url"`
	APIKey       string `json:"apiKey"`
	Model        string `json:"model"`
	Format       string `json:"format"`
	AuthType     string `json:"authType"`
	BodyTemplate string `json:"bodyTemplate"`
	AudioField   string `json:"audioField"`
	PCMRate      string `json:"pcmRate"`
	Timeout      string `json:"timeout"`
	Insecure     bool   `json:"insecure"`
}

// ProviderError is a failed synthesis. Status is the HTTP status returned to the browser,
// Upstream the provider's own status (0 when the provider never answered).
type ProviderError struct {
	Msg      string
	Status   int
	Upstream int
	Detail   string
}

func (e *ProviderError) Error() string { return e.Msg }

func perr(status int, format string, a ...any) *ProviderError {
	return &ProviderError{Msg: fmt.Sprintf(format, a...), Status: status}
}

type SynthResult struct {
	Audio   []byte
	Mime    string
	Ext     string
	Model   string
	Warning string
	TTFBMs  int64 // time to the first audio byte (not just the response headers)
}

// Shared clients: connections are pooled and reused, which matters for load tests.
var (
	clientVerified = &http.Client{Transport: newTransport(false)}
	clientInsecure = &http.Client{Transport: newTransport(true)}
)

func newTransport(insecure bool) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns = 2000
	t.MaxIdleConnsPerHost = 1000
	// Only for the opt-in "skip TLS check" box (self-signed certificates).
	t.TLSClientConfig = &tls.Config{InsecureSkipVerify: insecure} //nolint:gosec
	return t
}

func env(name string) string { return strings.TrimSpace(os.Getenv(name)) }

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func timeoutOf(cfg ProviderConfig) time.Duration {
	if s, err := strconv.ParseFloat(strings.TrimSpace(cfg.Timeout), 64); err == nil && s >= 1 {
		return time.Duration(s * float64(time.Second))
	}
	return defaultTimeout
}

func preview(b []byte) string {
	if len(b) > 2000 {
		b = b[:2000]
	}
	return strings.ToValidUTF8(string(b), "?")
}

// audioStartBytes is how much body must arrive before we say audio has started. Streaming servers
// send the response headers, and often a 44-byte WAV header, long before any sound.
const audioStartBytes = 256

// readTimed reads a body to the end and reports when audio started arriving.
func readTimed(r io.Reader, start time.Time) ([]byte, time.Duration, error) {
	var buf bytes.Buffer
	var first time.Duration
	chunk := make([]byte, 16<<10)
	for {
		n, err := r.Read(chunk)
		buf.Write(chunk[:n])
		if first == 0 && buf.Len() >= audioStartBytes {
			first = time.Since(start)
		}
		if err != nil {
			if first == 0 {
				first = time.Since(start)
			}
			if err == io.EOF {
				err = nil
			}
			return buf.Bytes(), first, err
		}
	}
}

// httpDo sends a request and returns (body, content type, time to first audio byte in ms).
func httpDo(ctx context.Context, method, target string, headers map[string]string, body []byte,
	timeout time.Duration, insecure bool) ([]byte, string, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, "", 0, perr(400, "Bad URL '%s': %v", target, err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := clientVerified
	if insecure {
		client = clientInsecure
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, "", 0, perr(504, "No complete response within %gs", timeout.Seconds())
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, "", 0, perr(502, "Could not reach %s (%v)", target, err)
	}
	defer resp.Body.Close()
	data, ttfb, err := readTimed(resp.Body, start)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, "", 0, perr(504, "No complete response within %gs", timeout.Seconds())
		}
		return nil, "", 0, perr(502, "Connection dropped while reading the response (%v)", err)
	}
	if resp.StatusCode >= 400 {
		return nil, "", 0, &ProviderError{
			Msg:    fmt.Sprintf("Provider answered HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode)),
			Status: 502, Upstream: resp.StatusCode, Detail: preview(data),
		}
	}
	ctype, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return data, strings.ToLower(ctype), ttfb.Milliseconds(), nil
}

// sniffAudio detects common audio containers from their first bytes.
func sniffAudio(b []byte) (string, string) {
	switch {
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WAVE":
		return "audio/wav", "wav"
	case len(b) >= 3 && string(b[:3]) == "ID3":
		return "audio/mpeg", "mp3"
	case len(b) >= 2 && b[0] == 0xFF && b[1]&0xF6 == 0xF0:
		return "audio/aac", "aac" // ADTS
	case len(b) >= 2 && b[0] == 0xFF && b[1]&0xE0 == 0xE0:
		return "audio/mpeg", "mp3"
	case len(b) >= 4 && string(b[:4]) == "OggS":
		return "audio/ogg", "ogg"
	case len(b) >= 4 && string(b[:4]) == "fLaC":
		return "audio/flac", "flac"
	case len(b) >= 8 && string(b[4:8]) == "ftyp":
		return "audio/mp4", "m4a"
	case len(b) >= 4 && string(b[:4]) == "\x1aE\xdf\xa3":
		return "audio/webm", "webm"
	}
	return "", ""
}

func pcmToWAV(pcm []byte, rate int) []byte {
	const channels, bits = 1, 16
	block := channels * bits / 8
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+len(pcm)))
	buf.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(channels), uint32(rate), uint32(rate * block),
		uint16(block), uint16(bits)} {
		_ = binary.Write(&buf, binary.LittleEndian, v)
	}
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(pcm)))
	buf.Write(pcm)
	return buf.Bytes()
}

func finalizeAudio(data []byte, upstreamType, pcmRate string) (*SynthResult, error) {
	if len(data) == 0 {
		return nil, perr(502, "Provider returned an empty response")
	}
	if m, ext := sniffAudio(data); m != "" {
		return &SynthResult{Audio: data, Mime: m, Ext: ext}, nil
	}
	if pcmRate = strings.TrimSpace(pcmRate); pcmRate != "" {
		rate, err := strconv.Atoi(pcmRate)
		if err != nil || rate <= 0 {
			return nil, perr(400, "PCM sample rate '%s' is not a number", pcmRate)
		}
		return &SynthResult{Audio: pcmToWAV(data, rate), Mime: "audio/wav", Ext: "wav"}, nil
	}
	if ext, ok := audioExt[upstreamType]; ok {
		return &SynthResult{Audio: data, Mime: upstreamType, Ext: ext}, nil
	}
	if strings.HasPrefix(upstreamType, "text/") || strings.HasSuffix(upstreamType, "json") ||
		strings.HasSuffix(upstreamType, "html") || strings.HasSuffix(upstreamType, "xml") {
		e := perr(502, "Provider returned %s, not audio", upstreamType)
		e.Detail = preview(data)
		return nil, e
	}
	return &SynthResult{Audio: data, Mime: "application/octet-stream", Ext: "bin",
		Warning: "Unrecognised audio format. If your server returns raw 16-bit PCM, set 'Raw PCM sample rate' under Advanced."}, nil
}

func fillPlaceholders(node any, text string) any {
	switch v := node.(type) {
	case string:
		return strings.ReplaceAll(v, "{{text}}", text)
	case []any:
		for i := range v {
			v[i] = fillPlaceholders(v[i], text)
		}
		return v
	case map[string]any:
		for k := range v {
			v[k] = fillPlaceholders(v[k], text)
		}
		return v
	}
	return node
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func looksLikeAudioValue(s string) bool {
	return len(s) > 64 || strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") ||
		strings.HasPrefix(s, "data:") || strings.HasPrefix(s, "/")
}

func findAudioValue(node any, depth int) string {
	if depth > 6 {
		return ""
	}
	var children []any
	switch v := node.(type) {
	case map[string]any:
		for _, key := range audioJSONKeys {
			if s, ok := v[key].(string); ok && looksLikeAudioValue(s) {
				return s
			}
		}
		for _, key := range sortedKeys(v) {
			children = append(children, v[key])
		}
	case []any:
		children = v
	default:
		return ""
	}
	for _, child := range children {
		if found := findAudioValue(child, depth+1); found != "" {
			return found
		}
	}
	return ""
}

// audioFromJSON pulls audio out of a JSON response: a base64 string, a data: URI, or a URL to fetch.
func audioFromJSON(ctx context.Context, raw []byte, fieldPath, baseURL string, headers map[string]string,
	timeout time.Duration, insecure bool) ([]byte, error) {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		e := perr(502, "Provider returned invalid JSON")
		e.Detail = preview(raw)
		return nil, e
	}
	var value string
	if fieldPath = strings.TrimSpace(fieldPath); fieldPath != "" {
		var cur any = doc
		for _, part := range strings.Split(fieldPath, ".") {
			switch c := cur.(type) {
			case map[string]any:
				cur = c[part]
			case []any:
				i, err := strconv.Atoi(part)
				if err != nil || i < 0 || i >= len(c) {
					cur = nil
				} else {
					cur = c[i]
				}
			default:
				cur = nil
			}
		}
		value, _ = cur.(string)
	} else {
		value = findAudioValue(doc, 0)
	}
	if value == "" {
		e := perr(502, "JSON response did not contain audio. Set 'Audio field in JSON response' under Advanced (e.g. data.audio).")
		e.Detail = preview(raw)
		return nil, e
	}
	if strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://") || strings.HasPrefix(value, "/") {
		base, err := url.Parse(baseURL)
		ref, err2 := url.Parse(value)
		if err != nil || err2 != nil {
			return nil, perr(502, "Audio URL '%s' is not valid", value)
		}
		auth := map[string]string{}
		for k, v := range headers {
			if k == "Authorization" || k == "X-API-Key" {
				auth[k] = v
			}
		}
		data, _, _, err := httpDo(ctx, http.MethodGet, base.ResolveReference(ref).String(), auth, nil, timeout, insecure)
		return data, err
	}
	if strings.HasPrefix(value, "data:") {
		if i := strings.Index(value, ","); i >= 0 {
			value = value[i+1:]
		}
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if data, err := enc.DecodeString(strings.TrimSpace(value)); err == nil {
			return data, nil
		}
	}
	e := perr(502, "Audio field is not valid base64")
	e.Detail = preview([]byte(value))
	return nil, e
}

func synthDeepgram(ctx context.Context, cfg ProviderConfig, text string) (*SynthResult, error) {
	key := firstNonEmpty(cfg.APIKey, env("DEEPGRAM_API_KEY"))
	if key == "" {
		return nil, perr(400, "Deepgram API key is missing. Add it on the Providers tab or set DEEPGRAM_API_KEY in .env.")
	}
	u, err := url.Parse(firstNonEmpty(cfg.URL, env("DEEPGRAM_URL"), deepgramDefaultURL))
	if err != nil {
		return nil, perr(400, "Bad Deepgram URL: %v", err)
	}
	q := u.Query()
	if m := strings.TrimSpace(cfg.Model); m != "" {
		q.Set("model", m)
	}
	if q.Get("model") == "" {
		q.Set("model", deepgramDefaultModel)
	}
	if cfg.Format == "wav" {
		q.Set("encoding", "linear16")
		q.Set("container", "wav")
		q.Set("sample_rate", "24000")
	}
	u.RawQuery = q.Encode()
	body, _ := json.Marshal(map[string]string{"text": text})
	headers := map[string]string{"Authorization": "Token " + key, "Content-Type": "application/json"}
	data, ctype, ttfb, err := httpDo(ctx, http.MethodPost, u.String(), headers, body, timeoutOf(cfg), false)
	if err != nil {
		return nil, err
	}
	res, err := finalizeAudio(data, ctype, "")
	if err != nil {
		return nil, err
	}
	res.TTFBMs, res.Model = ttfb, q.Get("model")
	return res, nil
}

// addAuth puts the key in a header (never in the URL, which ends up in logs).
func addAuth(headers map[string]string, authType, key string) {
	if key == "" {
		return
	}
	switch authType {
	case "token":
		headers["Authorization"] = "Token " + key
	case "x-api-key":
		headers["X-API-Key"] = key
	case "raw":
		headers["Authorization"] = key
	default:
		headers["Authorization"] = "Bearer " + key
	}
}

func synthSelfHosted(ctx context.Context, provider string, cfg ProviderConfig, text string) (*SynthResult, error) {
	name, prefix := providerNames[provider], envPrefixes[provider]
	target := firstNonEmpty(cfg.URL, env(prefix+"_URL"))
	if target == "" {
		return nil, perr(400, "%s URL is missing. Add it on the Providers tab or set %s_URL in .env.", name, prefix)
	}
	headers := map[string]string{"Content-Type": "application/json", "Accept": "audio/*, application/json;q=0.9, */*;q=0.5"}
	addAuth(headers, cfg.AuthType, firstNonEmpty(cfg.APIKey, env(prefix+"_API_KEY")))
	template := cfg.BodyTemplate
	if strings.TrimSpace(template) == "" {
		template = `{"input": "{{text}}"}`
	}
	if !strings.Contains(template, "{{text}}") {
		return nil, perr(400, "Request body template must contain the {{text}} placeholder.")
	}
	var payload any
	if err := json.Unmarshal([]byte(template), &payload); err != nil {
		return nil, perr(400, "Request body template is not valid JSON: %v", err)
	}
	payload = fillPlaceholders(payload, text)
	body, _ := json.Marshal(payload)

	timeout, insecure := timeoutOf(cfg), cfg.Insecure
	begin := time.Now()
	data, ctype, ttfb, err := httpDo(ctx, http.MethodPost, target, headers, body, timeout, insecure)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(data)
	isJSON := strings.HasSuffix(ctype, "json")
	if m, _ := sniffAudio(data); m == "" && len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		isJSON = true
	}
	if isJSON {
		if data, err = audioFromJSON(ctx, data, cfg.AudioField, target, headers, timeout, insecure); err != nil {
			return nil, err
		}
		ctype = ""
		ttfb = time.Since(begin).Milliseconds() // audio inside JSON is only usable once it has all arrived
	}
	res, err := finalizeAudio(data, ctype, cfg.PCMRate)
	if err != nil {
		return nil, err
	}
	res.TTFBMs = ttfb
	if m, ok := payload.(map[string]any); ok {
		var parts []string
		for _, k := range []string{"model", "voice"} {
			if v, ok := m[k]; ok && v != nil && fmt.Sprint(v) != "" {
				parts = append(parts, fmt.Sprint(v))
			}
		}
		res.Model = strings.Join(parts, " / ")
	}
	return res, nil
}

func synthesize(ctx context.Context, provider string, cfg ProviderConfig, text string) (*SynthResult, error) {
	if provider == "deepgram" {
		return synthDeepgram(ctx, cfg, text)
	}
	return synthSelfHosted(ctx, provider, cfg, text)
}

var (
	saveMu     sync.Mutex
	unsafeName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
)

// saveOutput writes a clip to outputs/<date>/<time>_<provider>_<label>.<ext> and returns the relative path.
func saveOutput(outputs string, audio []byte, ext, provider, label string) (string, error) {
	now := time.Now()
	safe := strings.Trim(unsafeName.ReplaceAllString(label, "-"), "-")
	if len(safe) > 60 {
		safe = safe[:60]
	}
	if safe == "" {
		safe = "sample"
	}
	day := now.Format("2006-01-02")
	stem := fmt.Sprintf("%s%03d_%s_%s", now.Format("150405"), now.Nanosecond()/1e6, provider, safe)
	saveMu.Lock()
	defer saveMu.Unlock()
	if err := os.MkdirAll(filepath.Join(outputs, day), 0o755); err != nil {
		return "", err
	}
	name := stem + "." + ext
	for n := 2; ; n++ {
		if _, err := os.Stat(filepath.Join(outputs, day, name)); errors.Is(err, os.ErrNotExist) {
			break
		}
		name = fmt.Sprintf("%s-%d.%s", stem, n, ext)
	}
	if err := os.WriteFile(filepath.Join(outputs, day, name), audio, 0o644); err != nil {
		return "", err
	}
	return day + "/" + name, nil
}
