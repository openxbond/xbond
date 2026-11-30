package daemon

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCloudHTTPClientUsesWorkingLocalProxy(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write([]byte("target:" + string(body)))
	}))
	defer target.Close()

	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		body, _ := io.ReadAll(r.Body)
		req, err := http.NewRequestWithContext(r.Context(), r.Method, r.URL.String(), strings.NewReader(string(body)))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer proxy.Close()

	client := newCloudHTTPClient(func() string { return proxy.URL })
	resp, err := client.Post(target.URL, "application/x-www-form-urlencoded", strings.NewReader("client_id=xbond-app"))
	if err != nil {
		t.Fatalf("post via proxy failed: %v", err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "target:client_id=xbond-app" {
		t.Fatalf("unexpected body: %q", got)
	}
	if proxyHits.Load() != 1 || targetHits.Load() != 1 {
		t.Fatalf("expected 1 proxy hit and 1 target hit, got proxy=%d target=%d", proxyHits.Load(), targetHits.Load())
	}
}

func TestCloudHTTPClientFallsBackToDirectOnDeadProxy(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write([]byte("direct:" + string(body)))
	}))
	defer target.Close()

	// Closed local port simulates a proxy that stopped or failed to connect.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadProxyURL := "http://" + ln.Addr().String()
	_ = ln.Close()

	client := newCloudHTTPClient(func() string { return deadProxyURL })
	resp, err := client.Post(target.URL, "application/x-www-form-urlencoded", strings.NewReader("device=1&scope=api"))
	if err != nil {
		t.Fatalf("post should fall back to direct: %v", err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "direct:device=1&scope=api" {
		t.Fatalf("unexpected fallback body: %q", got)
	}
	if targetHits.Load() != 1 {
		t.Fatalf("expected 1 direct target hit, got %d", targetHits.Load())
	}
}

func TestCloudHTTPClientGoesDirectWhenNoLocalProxy(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer target.Close()

	client := newCloudHTTPClient(func() string { return "" })
	resp, err := client.Get(target.URL)
	if err != nil {
		t.Fatalf("direct get failed: %v", err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "ok" {
		t.Fatalf("unexpected body: %q", got)
	}
}

func TestCloudHTTPClientSkipsFallbackWhenContextCanceled(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_, _ = w.Write([]byte("unexpected"))
	}))
	defer target.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadProxyURL := "http://" + ln.Addr().String()
	_ = ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	client := newCloudHTTPClient(func() string { return deadProxyURL })
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.URL, strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Do(req); err == nil {
		t.Fatal("expected error for canceled context")
	}
	if targetHits.Load() != 0 {
		t.Fatalf("direct fallback must not run after ctx cancel, got %d hits", targetHits.Load())
	}
}
