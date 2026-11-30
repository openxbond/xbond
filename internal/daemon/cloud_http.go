package daemon

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const maxCloudRequestBodyBytes = 1 << 20

// newCloudHTTPClient returns an HTTP client for Cloud OAuth and tRPC calls.
// When the local proxy core is running, requests try it first and fall back
// to direct (or env-configured proxy) on transport failure.
func newCloudHTTPClient(localProxy func() string) *http.Client {
	return &http.Client{
		Transport: &cloudFallbackTransport{
			localProxy: localProxy,
			direct:     cloneDefaultTransport(),
		},
	}
}

func cloneDefaultTransport() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		return base.Clone()
	}
	return &http.Transport{Proxy: http.ProxyFromEnvironment}
}

type cloudFallbackTransport struct {
	localProxy func() string
	direct     http.RoundTripper

	mu             sync.Mutex
	proxyURL       string
	proxyTransport *http.Transport
}

func (t *cloudFallbackTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var proxyURL string
	if t.localProxy != nil {
		proxyURL = t.localProxy()
	}
	if proxyURL == "" {
		return t.direct.RoundTrip(req)
	}
	proxyTransport, err := t.transportForProxy(proxyURL)
	if err != nil {
		return t.direct.RoundTrip(req)
	}

	body, hasBody, err := readAndCloseBody(req)
	if err != nil {
		return nil, err
	}

	attempt1 := cloneRequestWithBody(req, body, hasBody)
	resp, proxyErr := proxyTransport.RoundTrip(attempt1)
	if proxyErr == nil {
		return resp, nil
	}
	if req.Context().Err() != nil {
		return nil, proxyErr
	}

	attempt2 := cloneRequestWithBody(req, body, hasBody)
	resp, directErr := t.direct.RoundTrip(attempt2)
	if directErr == nil {
		return resp, nil
	}
	return nil, fmt.Errorf("cloud request failed via local proxy (%v) and directly: %w", proxyErr, directErr)
}

func (t *cloudFallbackTransport) transportForProxy(rawURL string) (*http.Transport, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.proxyTransport != nil && t.proxyURL == rawURL {
		return t.proxyTransport, nil
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if t.proxyTransport != nil {
		t.proxyTransport.CloseIdleConnections()
	}
	t.proxyURL = rawURL
	t.proxyTransport = &http.Transport{
		Proxy: http.ProxyURL(parsed),
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout:       60 * time.Second,
	}
	return t.proxyTransport, nil
}

func readAndCloseBody(req *http.Request) ([]byte, bool, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, false, nil
	}
	defer req.Body.Close()
	data, err := io.ReadAll(io.LimitReader(req.Body, maxCloudRequestBodyBytes+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > maxCloudRequestBodyBytes {
		return nil, false, fmt.Errorf("cloud request body exceeds %d bytes", maxCloudRequestBodyBytes)
	}
	return data, true, nil
}

func cloneRequestWithBody(req *http.Request, body []byte, hasBody bool) *http.Request {
	cloned := req.Clone(req.Context())
	if !hasBody {
		return cloned
	}
	cloned.ContentLength = int64(len(body))
	cloned.Body = io.NopCloser(bytes.NewReader(body))
	cloned.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	return cloned
}
