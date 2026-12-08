// Voice Bench server: serves the React UI (frontend/dist), proxies TTS calls to Deepgram / Chatterbox Nano,
// saves every clip under outputs/, and runs load tests and call simulations of the voice, the
// speech-to-text and the LLMs.
//
//	go run ./backend                 (from the project folder) -> http://localhost:8765
//	go run ./backend -port 8770 -no-browser
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type App struct {
	root, outputs, static, cases string

	loadMu sync.Mutex
	load   *LoadTest
	sim    *CallSim
	stt    *SttSim // loadMu guards these: only one of them may run at a time
	full   *FullSim
	llm    *LLMLoad
	convo  *ConvoSim
}

func main() {
	root := findRoot()
	loadEnvFile(filepath.Join(root, ".env"))
	defPort := 8765
	if p, err := strconv.Atoi(env("PORT")); err == nil {
		defPort = p
	}
	defHost := firstNonEmpty(env("HOST"), "127.0.0.1")
	host := flag.String("host", defHost, "addresses to listen on, separated by commas (127.0.0.1 = this computer only)")
	port := flag.Int("port", defPort, "port to listen on")
	noBrowser := flag.Bool("no-browser", false, "don't open a browser tab")
	flag.Parse()

	app := &App{
		root:    root,
		outputs: filepath.Join(root, "outputs"),
		static:  filepath.Join(root, "frontend", "dist"),
		cases:   filepath.Join(root, "test_cases.json"),
	}
	_ = os.MkdirAll(app.outputs, 0o755)

	lns, missed, err := listenAll(*host, *port)
	if err != nil {
		log.Fatalf("Could not start on port %d: another program may be using it, or the address may be wrong (%v).\nPick another port, e.g.:  -port %d", *port, err, *port+1)
	}
	log.SetFlags(log.Ltime)
	hosts := splitHosts(*host)
	addr := shownAddr(hosts[0], *port)
	log.Printf("Voice Bench running at %s  (Ctrl+C to stop)", addr)
	for _, ln := range lns[1:] {
		log.Printf("Also at http://%s  (anyone who can reach this address can use the app: there is no login)", ln.Addr())
	}
	for _, err := range missed {
		log.Printf("WARNING: %v", err)
	}
	log.Printf("Audio files are saved to %s", app.outputs)
	if _, err := os.Stat(filepath.Join(app.static, "index.html")); err != nil {
		log.Printf("WARNING: the UI is not built yet. Run:  cd frontend && npm install && npm run build")
	}
	if !*noBrowser {
		go func() { time.Sleep(500 * time.Millisecond); openInOS(addr) }()
	}
	srv := &http.Server{Handler: app.routes(), ReadHeaderTimeout: 10 * time.Second}
	for _, ln := range lns[1:] {
		go func() { log.Fatal(srv.Serve(ln)) }()
	}
	log.Fatal(srv.Serve(lns[0]))
}

// splitHosts reads a comma-separated list of addresses, without blanks or repeats.
func splitHosts(list string) []string {
	var hosts []string
	for _, h := range strings.Split(list, ",") {
		if h = strings.TrimSpace(h); h != "" && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// listenAll opens the port on each address. The first one must work. The rest may not, so the app
// still starts when, say, this PC is off the network; missed says which ones and why.
func listenAll(list string, port int) (lns []net.Listener, missed []error, err error) {
	hosts := splitHosts(list)
	if len(hosts) == 0 {
		return nil, nil, errors.New("no address to listen on")
	}
	for i, h := range hosts {
		ln, err := net.Listen("tcp", net.JoinHostPort(h, strconv.Itoa(port)))
		switch {
		case err == nil:
			lns = append(lns, ln)
		case i == 0:
			return nil, nil, err
		default:
			missed = append(missed, fmt.Errorf("not available at %s: %w", shownAddr(h, port), err))
		}
	}
	return lns, missed, nil
}

func shownAddr(host string, port int) string {
	if host == "127.0.0.1" || host == "0.0.0.0" {
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port))
}

// findRoot returns the project folder (the one holding test_cases.json): the current
// directory, its parent (when started from backend/), or the executable's folder.
func findRoot() string {
	var candidates []string
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, wd, filepath.Dir(wd))
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Dir(exe), filepath.Dir(filepath.Dir(exe)))
	}
	for _, c := range candidates {
		if _, err := os.Stat(filepath.Join(c, "test_cases.json")); err == nil {
			return c
		}
	}
	wd, _ := os.Getwd()
	return wd
}

// loadEnvFile is a minimal .env loader (KEY=VALUE lines). Real environment variables win.
func loadEnvFile(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`)
		if _, set := os.LookupEnv(k); !set {
			os.Setenv(k, v)
		}
	}
}

func openInOS(target string) error {
	switch runtime.GOOS {
	case "windows":
		if strings.HasPrefix(target, "http") {
			return exec.Command("rundll32", "url.dll,FileProtocolHandler", target).Start()
		}
		return exec.Command("explorer", target).Start()
	case "darwin":
		return exec.Command("open", target).Start()
	default:
		return exec.Command("xdg-open", target).Start()
	}
}

// ----------------------------------------------------------------------------- routes

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/test-cases", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFile(w, r, a.cases)
	})
	mux.HandleFunc("GET /api/env", a.handleEnv)
	mux.HandleFunc("POST /api/tts", a.handleTTS)
	mux.HandleFunc("POST /api/open-outputs", a.handleOpenOutputs)
	mux.HandleFunc("GET /api/loadtest/status", a.handleLoadStatus)
	mux.HandleFunc("POST /api/loadtest/start", a.handleLoadStart)
	mux.HandleFunc("POST /api/loadtest/stop", a.handleLoadStop)
	mux.HandleFunc("GET /api/callsim/status", a.handleSimStatus)
	mux.HandleFunc("GET /api/callsim/lines", a.handleSimLines)
	mux.HandleFunc("GET /api/callsim/analysis", a.handleSimAnalysis)
	mux.HandleFunc("POST /api/callsim/start", a.handleSimStart)
	mux.HandleFunc("POST /api/callsim/stop", a.handleSimStop)
	mux.HandleFunc("GET /api/sttsim/status", a.handleSttStatus)
	mux.HandleFunc("GET /api/sttsim/turns", a.handleSttTurns)
	mux.HandleFunc("POST /api/sttsim/start", a.handleSttStart)
	mux.HandleFunc("POST /api/sttsim/stop", a.handleSttStop)
	mux.HandleFunc("POST /api/stt/test", a.handleSttTest)
	mux.HandleFunc("GET /api/fullcall/status", a.handleFullStatus)
	mux.HandleFunc("GET /api/fullcall/turns", a.handleFullTurns)
	mux.HandleFunc("POST /api/fullcall/start", a.handleFullStart)
	mux.HandleFunc("POST /api/fullcall/stop", a.handleFullStop)
	mux.HandleFunc("POST /api/llm/test", a.handleLLMTest)
	mux.HandleFunc("GET /api/llmload/status", a.handleLLMStatus)
	mux.HandleFunc("GET /api/llmload/worst", a.handleLLMWorst)
	mux.HandleFunc("GET /api/llmload/requests.csv", a.handleLLMCSV)
	mux.HandleFunc("POST /api/llmload/start", a.handleLLMStart)
	mux.HandleFunc("POST /api/llmload/stop", a.handleLLMStop)
	mux.HandleFunc("GET /api/llmcall/status", a.handleConvoStatus)
	mux.HandleFunc("GET /api/llmcall/lines", a.handleConvoLines)
	mux.HandleFunc("POST /api/llmcall/start", a.handleConvoStart)
	mux.HandleFunc("POST /api/llmcall/stop", a.handleConvoStop)
	mux.Handle("GET /outputs/", http.StripPrefix("/outputs/", noListing(http.FileServer(http.Dir(a.outputs)))))
	mux.HandleFunc("GET /", a.handleStatic)
	return sameOrigin(mux)
}

// allowedOrigin: the page served by this server, or the Vite dev server (npm run dev) on this machine.
func allowedOrigin(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Host == host {
		return true
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return u.Port() == "5173"
	}
	return false
}

// sameOrigin refuses POSTs from other web pages, so a random site can't spend your API credits.
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if origin := r.Header.Get("Origin"); origin != "" {
				if !allowedOrigin(origin, r.Host) {
					writeJSON(w, 403, map[string]any{"error": "Cross-origin request refused"})
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func noListing(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		h.ServeHTTP(w, r)
	})
}

// handleStatic serves the built React app; unknown paths fall back to index.html.
func (a *App) handleStatic(w http.ResponseWriter, r *http.Request) {
	index := filepath.Join(a.static, "index.html")
	if _, err := os.Stat(index); err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(503)
		fmt.Fprintln(w, "The UI is not built yet.\n\nRun:\n  cd frontend\n  npm install\n  npm run build\n\nthen refresh this page.")
		return
	}
	rel := filepath.FromSlash(strings.TrimPrefix(r.URL.Path, "/"))
	if rel != "" {
		full := filepath.Join(a.static, rel)
		if strings.HasPrefix(full, a.static) {
			if st, err := os.Stat(full); err == nil && !st.IsDir() {
				if strings.HasPrefix(r.URL.Path, "/assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable") // hashed file names
				}
				http.ServeFile(w, r, full)
				return
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, index)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *App) handleEnv(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{}
	for p, prefix := range envPrefixes { // tells the UI which values come from .env (never the keys themselves)
		out[p] = map[string]any{"apiKey": env(prefix+"_API_KEY") != "", "url": env(prefix + "_URL"), "keyVar": prefix + "_API_KEY"}
	}
	out["stt"] = map[string]any{"apiKey": env("STT_API_KEY") != "", "url": env("STT_URL"), "model": env("STT_MODEL"), "keyVar": "STT_API_KEY"}
	out["llm"] = map[string]any{"apiKey": env("LLM_API_KEY") != "", "url": env("LLM_URL"), "model": env("LLM_MODEL"), "keyVar": "LLM_API_KEY"}
	writeJSON(w, 200, out)
}

func (a *App) handleTTS(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider string         `json:"provider"`
		Config   ProviderConfig `json:"config"`
		Text     string         `json:"text"`
		Label    string         `json:"label"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "Request body must be JSON"})
		return
	}
	req.Text = strings.TrimSpace(req.Text)
	if _, ok := providerNames[req.Provider]; !ok {
		writeJSON(w, 400, map[string]any{"error": fmt.Sprintf("Unknown provider '%s'", req.Provider)})
		return
	}
	if req.Text == "" {
		writeJSON(w, 400, map[string]any{"error": "Text is empty"})
		return
	}
	if req.Label == "" {
		req.Label = "sample"
	}
	start := time.Now()
	res, err := synthesize(r.Context(), req.Provider, req.Config, req.Text)
	total := time.Since(start).Milliseconds()
	if err != nil {
		pe := &ProviderError{Msg: err.Error(), Status: 502}
		errors.As(err, &pe)
		log.Printf("%-8s %-24s FAILED %6d ms  %s", req.Provider, req.Label, total, pe.Msg)
		var upstream any
		if pe.Upstream > 0 {
			upstream = pe.Upstream
		}
		writeJSON(w, pe.Status, map[string]any{"error": pe.Msg, "upstream_status": upstream, "detail": pe.Detail, "total_ms": total})
		return
	}
	rel, err := saveOutput(a.outputs, res.Audio, res.Ext, req.Provider, req.Label)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "Could not save the audio file: " + err.Error()})
		return
	}
	log.Printf("%-8s %-24s ok     %6d ms  outputs/%s", req.Provider, req.Label, total, rel)
	h := w.Header()
	h.Set("Content-Type", res.Mime)
	h.Set("Content-Length", strconv.Itoa(len(res.Audio)))
	h.Set("Cache-Control", "no-store")
	h.Set("X-TTFB-Ms", strconv.FormatInt(res.TTFBMs, 10))
	h.Set("X-Total-Ms", strconv.FormatInt(total, 10))
	h.Set("X-File", url.PathEscape(rel))
	h.Set("X-Model", url.PathEscape(res.Model))
	if res.Warning != "" {
		h.Set("X-Warning", url.PathEscape(res.Warning))
	}
	_, _ = w.Write(res.Audio)
}

func (a *App) handleOpenOutputs(w http.ResponseWriter, r *http.Request) {
	_ = os.MkdirAll(a.outputs, 0o755)
	if err := openInOS(a.outputs); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error(), "path": a.outputs})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "path": a.outputs})
}

// busyLocked says what is already running, if anything. Two tests at once would distort each other.
func (a *App) busyLocked() string {
	if a.load != nil && a.load.Running() {
		return "A load test is already running"
	}
	if a.sim != nil && a.sim.Running() {
		return "A call simulation is already running"
	}
	if a.stt != nil && a.stt.Running() {
		return "An STT simulation is already running"
	}
	if a.full != nil && a.full.Running() {
		return "A full call simulation is already running"
	}
	if a.llm != nil && a.llm.Running() {
		return "An LLM load test is already running"
	}
	if a.convo != nil && a.convo.Running() {
		return "An LLM call simulation is already running"
	}
	return ""
}

func (a *App) currentLoad() *LoadTest { a.loadMu.Lock(); defer a.loadMu.Unlock(); return a.load }

func (a *App) handleLoadStatus(w http.ResponseWriter, r *http.Request) {
	if t := a.currentLoad(); t != nil {
		writeJSON(w, 200, t.Snapshot())
		return
	}
	writeJSON(w, 200, LoadSnapshot{Phases: []PhaseSnapshot{}})
}

func (a *App) handleLoadStop(w http.ResponseWriter, r *http.Request) {
	t := a.currentLoad()
	if t == nil {
		writeJSON(w, 200, LoadSnapshot{Phases: []PhaseSnapshot{}})
		return
	}
	t.Stop()
	writeJSON(w, 200, t.Snapshot())
}

func (a *App) handleLoadStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Phases []struct {
			Provider string         `json:"provider"`
			Config   ProviderConfig `json:"config"`
			Texts    []string       `json:"texts"`
			RPS      float64        `json:"rps"`
			Total    int            `json:"total"`
		} `json:"phases"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "Request body must be JSON"})
		return
	}
	var phases []*LoadPhase
	for _, ph := range req.Phases {
		name, ok := providerNames[ph.Provider]
		if !ok {
			writeJSON(w, 400, map[string]any{"error": fmt.Sprintf("Unknown provider '%s'", ph.Provider)})
			return
		}
		var texts []string
		for _, t := range ph.Texts {
			if t = strings.TrimSpace(t); t != "" {
				texts = append(texts, t)
			}
		}
		switch {
		case len(texts) == 0:
			writeJSON(w, 400, map[string]any{"error": name + ": no test sentences to send"})
			return
		case ph.RPS <= 0 || ph.RPS > 5000 || ph.Total < 1 || ph.Total > 100000:
			writeJSON(w, 400, map[string]any{"error": name + ": rate must be 0-5000 req/s and requests 1-100000"})
			return
		}
		phases = append(phases, newLoadPhase(ph.Provider, ph.Config, texts, ph.RPS, ph.Total))
	}
	if len(phases) == 0 {
		writeJSON(w, 400, map[string]any{"error": "Tick at least one provider for the load test"})
		return
	}
	a.loadMu.Lock()
	if msg := a.busyLocked(); msg != "" {
		a.loadMu.Unlock()
		writeJSON(w, 409, map[string]any{"error": msg})
		return
	}
	t := newLoadTest(phases, a.outputs)
	a.load = t
	a.loadMu.Unlock()
	go t.Run()
	writeJSON(w, 200, t.Snapshot())
}
