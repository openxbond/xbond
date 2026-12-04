package sub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/openxbond/xbond/internal/version"
)

// redactURL strips everything after the path — query (subscription tokens
// ride it), userinfo, fragment — so a fetch target can appear in an error
// without its secrets.
func redactURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "(unparsed fetch target)"
	}
	parsed.RawQuery = ""
	parsed.User = nil
	parsed.Fragment = ""
	if parsed.Path == "" {
		parsed.Path = "/"
	}
	return parsed.String()
}

// redactedFetchError rewrites transport errors so their embedded request
// URL never carries the subscription token into the persisted error field,
// the UI, or the CLI. url.Error embeds the full URL verbatim, so the exact
// string replacement is enough; anything else passes through unchanged.
func redactedFetchError(err error, fetchURL string) error {
	if err == nil {
		return nil
	}
	if fetchURL == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), fetchURL, redactURL(fetchURL)))
}

type FetchOptions struct {
	ETag string
	// ProxyURL routes the fetch through a proxy (http:// or socks5://);
	// empty fetches directly. The update channel resolves it — the daemon
	// owns engine state, so "self" becomes http://127.0.0.1:<mixed-port>
	// there.
	ProxyURL string
	Timeout  time.Duration
	// OnProgress reports cumulative bytes read and the total size when the
	// response carries Content-Length (-1 otherwise). Nil disables reporting.
	OnProgress func(read, total int64)
	// InstallHeader carries the X-XBond-Install beacon value (telemetry.Header)
	// for XBond-owned fetches; empty omits it. Universal subscriptions never
	// set it — third-party servers learn nothing about the install.
	InstallHeader string
}

// FetchError distinguishes a failed subscription request from validation or storage failures.
type FetchError struct{ Err error }

func (e *FetchError) Error() string { return e.Err.Error() }
func (e *FetchError) Unwrap() error { return e.Err }

type FetchResponse struct {
	StatusCode       int
	NotModified      bool
	Body             []byte
	ETag             string
	Quota            *QuotaInfo
	UpdateInterval   int
	WebPageURL       string
	Filename         string
	Health           SubscriptionHealth
	ErrorMessage     string
	RetryAfterHeader int
}

// normalizeRenderLang maps UI locale IDs (zh-CN, en-US, ...) onto the render
// languages accepted by /api/subscription/config. Unknown values fall back to
// the product default: the language only changes display names, so a working
// subscription is more useful than rejecting the fetch.
func normalizeRenderLang(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "zh", "zh-cn", "zh_cn", "zh-sg", "zh_sg", "zh-hans", "zh_hans":
		return "zh"
	case "zh-hk", "zh_hk", "zh-tw", "zh_tw", "zh-mo", "zh_mo", "zh-hant", "zh_hant":
		return "zh-HK"
	case "en", "en-us", "en_us", "en-gb", "en_gb":
		return "en"
	case "ko", "ko-kr", "ko_kr":
		return "ko"
	case "fa", "fa-ir", "fa_ir":
		return "fa"
	case "ru", "ru-ru", "ru_ru":
		return "ru"
	default:
		return "zh-HK"
	}
}

func BuildXBondURL(origin, token, protocol, lang string) string {
	if origin == "" {
		origin = "https://www.xbond.net"
	}
	origin = strings.TrimSuffix(origin, "/")

	if protocol == "" {
		protocol = "vless-reality"
	}
	lang = normalizeRenderLang(lang)

	q := url.Values{}
	q.Set("token", token)
	q.Set("target", "sing-box")
	q.Set("protocol", protocol)
	q.Set("lang", lang)

	return fmt.Sprintf("%s/api/subscription/config?%s", origin, q.Encode())
}

func subscriptionUserAgent() string {
	return fmt.Sprintf("xbond/%s Clash.Meta/%s mihomo/%s", version.Version, version.CoreVersion, version.CoreVersion)
}

func ProbeGatewayHealth(ctx context.Context, origin, proxyURL string) (bool, error) {
	origin = strings.TrimSuffix(origin, "/")
	nonceBytes := make([]byte, 16)
	_, _ = rand.Read(nonceBytes)
	nonce := hex.EncodeToString(nonceBytes)

	probeURL := fmt.Sprintf("%s/api/subscription/health?nonce=%s", origin, nonce)

	client := createHTTPClient(proxyURL, 3*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return false, err
	}

	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", subscriptionUserAgent())

	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("probe returned status %d", resp.StatusCode)
	}

	var res struct {
		OK    bool   `json:"ok"`
		Nonce string `json:"nonce"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return false, err
	}

	return res.OK && res.Nonce == nonce, nil
}

func FetchSubscription(ctx context.Context, fetchURL string, opts FetchOptions) (*FetchResponse, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		// Subscription configs are megabytes and direct lines can run at
		// tens of KB/s (2.6 MB measured at ~39 KB/s = 67 s); a short default
		// times out every cold fetch before the body finishes.
		timeout = 120 * time.Second
	}

	client := createHTTPClient(opts.ProxyURL, timeout)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fetchURL, nil)
	if err != nil {
		return nil, redactedFetchError(fmt.Errorf("failed to create request: %w", err), fetchURL)
	}

	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", subscriptionUserAgent())
	if opts.InstallHeader != "" {
		req.Header.Set("X-XBond-Install", opts.InstallHeader)
	}

	if opts.ETag != "" {
		req.Header.Set("If-None-Match", opts.ETag)
	}

	resp, err := client.Do(req)
	if err != nil {
		fetchErr := redactedFetchError(err, fetchURL)
		return &FetchResponse{
			Health:       HealthTransientError,
			ErrorMessage: fetchErr.Error(),
		}, fetchErr
	}
	defer resp.Body.Close()

	result := &FetchResponse{
		StatusCode: resp.StatusCode,
		ETag:       resp.Header.Get("ETag"),
	}

	// Parse Userinfo header
	if userinfo := resp.Header.Get("Subscription-Userinfo"); userinfo != "" {
		result.Quota = ParseQuotaHeader(userinfo)
	}

	// Parse Profile-Update-Interval header (clamped to 10m - 168h)
	if intervalStr := resp.Header.Get("Profile-Update-Interval"); intervalStr != "" {
		if hours, err := strconv.Atoi(intervalStr); err == nil {
			if hours < 1 {
				hours = 1
			}
			if hours > 168 {
				hours = 168
			}
			result.UpdateInterval = hours
		}
	}

	// Parse Profile-Web-Page-Url
	if webURL := resp.Header.Get("Profile-Web-Page-Url"); webURL != "" {
		result.WebPageURL = webURL
	}

	// Parse Content-Disposition filename or Profile-Title (base64: or plain).
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		result.Filename = parseContentDispositionName(cd)
	}
	if result.Filename == "" {
		if title := strings.TrimSpace(resp.Header.Get("Profile-Title")); title != "" {
			result.Filename = parseProfileTitle(title)
		}
	}

	// Check status code
	if resp.StatusCode == http.StatusNotModified {
		result.NotModified = true
		result.Health = HealthOK
		return result, nil
	}

	var body io.Reader = resp.Body
	if opts.OnProgress != nil {
		body = &progressReader{r: resp.Body, total: resp.ContentLength, on: opts.OnProgress}
	}
	bodyBytes, err := io.ReadAll(body)
	if err != nil {
		result.Health = HealthTransientError
		result.ErrorMessage = fmt.Sprintf("failed to read response body: %v", err)
		return result, err
	}
	result.Body = bodyBytes

	switch resp.StatusCode {
	case http.StatusOK:
		result.Health = HealthOK
		return result, nil

	case http.StatusUnauthorized:
		result.Health = HealthCredentialInvalid
		result.ErrorMessage = "Subscription token is invalid or has expired."
		return result, fmt.Errorf("credential invalid: %s", string(bodyBytes))

	case http.StatusForbidden:
		bodyStr := string(bodyBytes)
		var errObj struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(bodyBytes, &errObj)
		errMsg := errObj.Error
		if errMsg == "" {
			errMsg = bodyStr
		}

		lower := strings.ToLower(errMsg)
		if strings.Contains(lower, "quota") {
			result.Health = HealthQuotaExhausted
			result.ErrorMessage = "Data quota exhausted."
		} else if strings.Contains(lower, "plan") {
			result.Health = HealthNoActivePlan
			result.ErrorMessage = "No active subscription plan."
		} else if strings.Contains(lower, "banned") {
			result.Health = HealthAccountBanned
			result.ErrorMessage = "Account is banned."
		} else {
			result.Health = HealthQuotaExhausted
			result.ErrorMessage = errMsg
		}
		return result, fmt.Errorf("forbidden: %s", errMsg)

	case http.StatusConflict:
		result.Health = HealthProxyTokenConflict
		result.ErrorMessage = "Proxy token conflict. Please rotate token in console."
		return result, fmt.Errorf("proxy token conflict: %s", string(bodyBytes))

	case http.StatusTooManyRequests:
		result.Health = HealthRateLimited
		result.ErrorMessage = "Rate limited by upstream server."
		if retryAfter := resp.Header.Get("Retry-After"); retryAfter != "" {
			if secs, err := strconv.Atoi(retryAfter); err == nil {
				result.RetryAfterHeader = secs
			}
		}
		return result, fmt.Errorf("rate limited")

	default:
		result.Health = HealthTransientError
		result.ErrorMessage = fmt.Sprintf("upstream server returned status %d", resp.StatusCode)
		return result, fmt.Errorf("upstream error %d: %s", resp.StatusCode, string(bodyBytes))
	}
}

func parseContentDispositionName(cd string) string {
	if _, params, err := mime.ParseMediaType(cd); err == nil {
		if fn := cleanProfileName(params["filename"]); fn != "" {
			return fn
		}
	}
	// Fallback for non-RFC-strict headers (e.g. unquoted UTF-8 or raw filename*=UTF-8''...).
	for _, part := range strings.Split(cd, ";") {
		part = strings.TrimSpace(part)
		lower := strings.ToLower(part)
		if strings.HasPrefix(lower, "filename*=") {
			raw := strings.Trim(part[len("filename*="):], `"' `)
			if idx := strings.Index(raw, "''"); idx >= 0 {
				raw = raw[idx+2:]
			}
			if fn := cleanProfileName(raw); fn != "" {
				return fn
			}
		}
	}
	for _, part := range strings.Split(cd, ";") {
		part = strings.TrimSpace(part)
		lower := strings.ToLower(part)
		if strings.HasPrefix(lower, "filename=") {
			raw := strings.Trim(part[len("filename="):], `"' `)
			if fn := cleanProfileName(raw); fn != "" {
				return fn
			}
		}
	}
	return ""
}

func parseProfileTitle(title string) string {
	trimmed := strings.TrimSpace(title)
	if len(trimmed) > len("base64:") && strings.EqualFold(trimmed[:len("base64:")], "base64:") {
		if decoded, err := decodeBase64Any(trimmed[len("base64:"):]); err == nil {
			trimmed = string(decoded)
		}
	}
	return cleanProfileName(trimmed)
}

func cleanProfileName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// Some panels percent-encode UTF-8 names inside plain filename="..."
	// rather than using RFC 5987 filename*=UTF-8''...; decode leniently.
	if strings.Contains(raw, "%") {
		raw = lenientUnescape(raw)
	}
	raw = strings.TrimSpace(raw)
	for _, suffix := range []string{".yaml", ".yml", ".json", ".conf", ".txt"} {
		if len(raw) > len(suffix) && strings.EqualFold(raw[len(raw)-len(suffix):], suffix) {
			raw = raw[:len(raw)-len(suffix)]
			break
		}
	}
	return strings.TrimSpace(raw)
}

func createHTTPClient(proxyURL string, timeout time.Duration) *http.Client {
	transport := &http.Transport{
		DisableKeepAlives: true,
	}

	if proxyURL != "" {
		if parsed, err := url.Parse(proxyURL); err == nil {
			transport.Proxy = http.ProxyURL(parsed)
		} else {
			// An invalid proxy URL fails the request with the reason instead
			// of silently falling back to direct.
			transport.Proxy = func(*http.Request) (*url.URL, error) {
				return nil, fmt.Errorf("invalid update proxy %q: %w", proxyURL, err)
			}
		}
	} else {
		// Explicitly disable any OS/env proxy to ensure direct-bypass
		transport.Proxy = nil
	}

	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}
}

// progressReader counts bytes as the body is consumed so callers can render
// download progress; the callback fires once per Read that returns data.
type progressReader struct {
	r     io.Reader
	n     int64
	total int64
	on    func(read, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.n += int64(n)
		if p.on != nil {
			p.on(p.n, p.total)
		}
	}
	return n, err
}
