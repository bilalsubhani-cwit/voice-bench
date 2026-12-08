package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestListenOnSeveralAddresses(t *testing.T) {
	port := freePort(t)
	// 192.0.2.1 is reserved for examples, so no PC has it: the app must still start without it.
	lns, missed, err := listenAll("127.0.0.1, 192.0.2.1,,127.0.0.1", port)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, ln := range lns {
			ln.Close()
		}
	}()
	if len(lns) != 1 || lns[0].Addr().String() != net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) {
		t.Fatalf("listeners: %v", lns)
	}
	if len(missed) != 1 || !strings.Contains(missed[0].Error(), "192.0.2.1") {
		t.Fatalf("missed: %v", missed)
	}

	// The first address is the main one: the app doesn't start without it.
	if more, _, err := listenAll("127.0.0.1,192.0.2.1", port); err == nil || len(more) != 0 {
		t.Fatalf("started on a port that is in use: %v %v", more, err)
	}
	if _, _, err := listenAll(" , ", port); err == nil {
		t.Fatal("started with no address")
	}
}

func TestShownAddress(t *testing.T) {
	for host, want := range map[string]string{
		"127.0.0.1": "http://localhost:8765", "0.0.0.0": "http://localhost:8765", "192.168.1.89": "http://192.168.1.89:8765",
	} {
		if got := shownAddr(host, 8765); got != want {
			t.Errorf("%s: %s, want %s", host, got, want)
		}
	}
}

// The page works from the network address, and other web pages are still refused.
func TestPostsFromNetworkAddress(t *testing.T) {
	h := sameOrigin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for origin, want := range map[string]int{
		"http://192.168.1.89:8765": 204, "http://192.168.1.50:8765": 403, "http://example.com": 403,
	} {
		r := httptest.NewRequest("POST", "http://192.168.1.89:8765/api/tts", nil)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: %d, want %d", origin, w.Code, want)
		}
	}
}
