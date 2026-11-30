package clientapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

// Config 指向 httptest 服务器：契约断言聚焦在请求形态（client_id/scope/
// resource 的位置与取值）与响应解析，协议轮询本身由 x/oauth2 上游测试覆盖。

func TestNewConfigEndpointShape(t *testing.T) {
	conf := NewConfig("https://api.example.com/")
	if conf.ClientID != ClientID {
		t.Errorf("client id: got %q", conf.ClientID)
	}
	if got := strings.Join(conf.Scopes, " "); got != Scope {
		t.Errorf("scopes: got %q, want %q", got, Scope)
	}
	if conf.Endpoint.AuthURL != "https://api.example.com/api/auth/oauth2/authorize" {
		t.Errorf("auth url: %q", conf.Endpoint.AuthURL)
	}
	if conf.Endpoint.DeviceAuthURL != "https://api.example.com/api/auth/device/code" {
		t.Errorf("device auth url: %q", conf.Endpoint.DeviceAuthURL)
	}
	if conf.Endpoint.TokenURL != "https://api.example.com/api/auth/oauth2/token" {
		t.Errorf("token url: %q", conf.Endpoint.TokenURL)
	}
	if conf.Endpoint.AuthStyle != oauth2.AuthStyleInParams {
		t.Errorf("public client must send client_id in params")
	}
}

func TestAuthCodeURLCarriesPKCEAndResource(t *testing.T) {
	conf := NewConfig("https://api.example.com")
	verifier := oauth2.GenerateVerifier()
	authURL := conf.AuthCodeURL(
		"state-1",
		oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("redirect_uri", "http://127.0.0.1:9/callback"),
		ResourceOption(),
	)
	for _, want := range []string{
		"client_id=" + ClientID,
		"response_type=code",
		"code_challenge_method=S256",
		"scope=" + strings.ReplaceAll(Scope, " ", "+"),
		"resource=" + strings.ReplaceAll(SubscriptionResource, ":", "%3A"),
		"state=state-1",
	} {
		if !strings.Contains(authURL, want) {
			t.Errorf("authorize url missing %q: %s", want, authURL)
		}
	}
}

func TestExchangeCarriesVerifierAndResource(t *testing.T) {
	var form map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		form = map[string]string{}
		for k := range r.Form {
			form[k] = r.FormValue(k)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "at-1",
			"refresh_token": "rt-1",
			"expires_in":    3600,
			"token_type":    "Bearer",
			"scope":         Scope,
		})
	}))
	defer server.Close()

	conf := NewConfig(server.URL)
	verifier := oauth2.GenerateVerifier()
	token, err := conf.Exchange(
		context.Background(), "the-code",
		oauth2.VerifierOption(verifier),
		oauth2.SetAuthURLParam("redirect_uri", "http://127.0.0.1:9/callback"),
		ResourceOption(),
	)
	if err != nil {
		t.Fatalf("exchange failed: %v", err)
	}
	if form["client_id"] != ClientID {
		t.Errorf("client_id must ride in the body for public clients: %+v", form)
	}
	if form["code_verifier"] != verifier {
		t.Errorf("pkce verifier mismatch: %+v", form)
	}
	if form["resource"] != SubscriptionResource {
		t.Errorf("resource missing: %+v", form)
	}
	if token.AccessToken != "at-1" || token.RefreshToken != "rt-1" {
		t.Errorf("unexpected token: %+v", token)
	}
}

func TestDeviceAuthCarriesContractAndParsesResponse(t *testing.T) {
	var form map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		form = map[string]string{}
		for k := range r.Form {
			form[k] = r.FormValue(k)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":               "dvc-1",
			"user_code":                 "ABCD-EFGH",
			"verification_uri":          "https://www.xbond.net/auth/activate",
			"verification_uri_complete": "https://www.xbond.net/auth/activate?user_code=ABCD-EFGH",
			"expires_in":                900,
			"interval":                  1,
		})
	}))
	defer server.Close()

	conf := NewConfig(server.URL)
	deviceAuth, err := conf.DeviceAuth(context.Background(), ResourceOption())
	if err != nil {
		t.Fatalf("device auth failed: %v", err)
	}
	if form["client_id"] != ClientID || form["scope"] != Scope ||
		form["resource"] != SubscriptionResource {
		t.Errorf("device auth request missing contract fields: %+v", form)
	}
	if deviceAuth.DeviceCode != "dvc-1" || deviceAuth.UserCode != "ABCD-EFGH" {
		t.Errorf("unexpected device auth response: %+v", deviceAuth)
	}
	if deviceAuth.VerificationURI != "https://www.xbond.net/auth/activate" {
		t.Errorf("verification URI: got %q", deviceAuth.VerificationURI)
	}
	if deviceAuth.VerificationURIComplete != "https://www.xbond.net/auth/activate?user_code=ABCD-EFGH" {
		t.Errorf("complete verification URI: got %q", deviceAuth.VerificationURIComplete)
	}
	if deviceAuth.Interval != 1 {
		t.Errorf("interval: got %d", deviceAuth.Interval)
	}
}

func TestDeviceAccessTokenPollsUntilApproved(t *testing.T) {
	var pollCount int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("resource") != SubscriptionResource {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		pollCount++
		w.Header().Set("Content-Type", "application/json")
		if pollCount == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "authorization_pending", "error_description": "waiting",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at-ok", "refresh_token": "rt-ok", "token_type": "Bearer",
			"expires_in": 3600, "scope": Scope,
		})
	}))
	defer server.Close()

	conf := NewConfig(server.URL)
	deviceAuth := &oauth2.DeviceAuthResponse{
		DeviceCode: "dvc-1",
		Interval:   1, // keep the test fast; slow_down handling is upstream-tested
	}
	token, err := conf.DeviceAccessToken(
		context.Background(), deviceAuth, ResourceOption(),
	)
	if err != nil {
		t.Fatalf("poll failed: %v", err)
	}
	if token.AccessToken != "at-ok" {
		t.Errorf("unexpected token: %+v", token)
	}
	if pollCount < 2 {
		t.Errorf("expected at least two polls, got %d", pollCount)
	}
}

func TestDeviceAccessTokenSurfacesDenial(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error": "access_denied", "error_description": "user rejected",
		})
	}))
	defer server.Close()

	conf := NewConfig(server.URL)
	deviceAuth := &oauth2.DeviceAuthResponse{DeviceCode: "dvc-1", Interval: 1}
	_, err := conf.DeviceAccessToken(context.Background(), deviceAuth, ResourceOption())
	var retrieveErr *oauth2.RetrieveError
	if !errors.As(err, &retrieveErr) || retrieveErr.ErrorCode != "access_denied" {
		t.Fatalf("denied: got %v, want access_denied RetrieveError", err)
	}
}

func TestFetchSubscriptionLink(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/trpc/user.credentials.subscriptionLink" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer at-1" {
			// 云 API 实测的 401 形态：批量数组 + legacy 错误项。
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"error": map[string]any{
					"message": "Authentication required",
					"code":    -32001,
					"data":    map[string]any{"code": "UNAUTHORIZED", "httpStatus": 401},
				},
			}})
			return
		}
		if r.URL.Query().Get("batch") != "1" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"result": map[string]any{
				"data": map[string]any{
					"subscriptionToken": "sub-abc",
					"fallbackDomains":   []string{"https://sub-01.xbond.dev", "https://sub-02.xbond.dev"},
				},
			},
		}})
	}))
	defer server.Close()

	link, err := FetchSubscriptionLink(context.Background(), server.URL, "at-1")
	if err != nil {
		t.Fatalf("fetch failed: %v", err)
	}
	if link.SubscriptionToken != "sub-abc" {
		t.Errorf("unexpected token: %q", link.SubscriptionToken)
	}
	if len(link.FallbackDomains) != 2 || link.FallbackDomains[0] != "https://sub-01.xbond.dev" {
		t.Errorf("unexpected domains: %+v", link.FallbackDomains)
	}

	if _, err := FetchSubscriptionLink(context.Background(), server.URL, "wrong"); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("wrong token: got %v, want ErrUnauthorized", err)
	}
}

func TestFetchSubscriptionLinkWithRefresh(t *testing.T) {
	tokenState := struct{ refresh string }{refresh: "rt-1"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/auth/oauth2/token"):
			_ = r.ParseForm()
			if r.FormValue("grant_type") != "refresh_token" ||
				r.FormValue("refresh_token") != tokenState.refresh {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			tokenState.refresh = "rt-2"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "at-2", "refresh_token": "rt-2",
				"expires_in": 3600, "token_type": "Bearer", "scope": Scope,
			})
		default:
			// tRPC: only the refreshed token passes.
			if r.Header.Get("Authorization") != "Bearer at-2" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"result": map[string]any{
					"data": map[string]any{
						"subscriptionToken": "sub-after-refresh",
						"fallbackDomains":   []string{},
					},
				},
			}})
		}
	}))
	defer server.Close()

	token := &oauth2.Token{AccessToken: "at-expired", RefreshToken: "rt-1"}
	link, err := FetchSubscriptionLinkWithRefresh(context.Background(), server.URL, token)
	if err != nil {
		t.Fatalf("fetch with refresh failed: %v", err)
	}
	if link.SubscriptionToken != "sub-after-refresh" {
		t.Errorf("unexpected token: %q", link.SubscriptionToken)
	}
	if token.AccessToken != "at-2" || token.RefreshToken != "rt-2" {
		t.Errorf("rotated values not written back: %+v", token)
	}
	// The refreshed token must be non-expiring so callers holding it can
	// reuse it without an immediate second refresh.
	if !token.Expiry.After(time.Now()) {
		t.Errorf("expiry not propagated: %+v", token.Expiry)
	}
}

func TestNormalizeLanguageHeader(t *testing.T) {
	cases := map[string]string{
		"zh_CN":   "zh",
		"zh-CN":   "zh",
		"zh_HK":   "zh-HK",
		"zh-TW":   "zh-HK",
		"en_US":   "en",
		"en-GB":   "en",
		"ko":      "ko",
		"fa":      "fa",
		"ru":      "ru",
		"ru-RU":   "ru",
		"":        "",
		"unknown": "",
	}
	for input, want := range cases {
		if got := NormalizeLanguageHeader(input); got != want {
			t.Errorf("NormalizeLanguageHeader(%q): got %q, want %q", input, got, want)
		}
	}
}

func TestFetchAccountOverviewContractAndLanguageHeader(t *testing.T) {
	var seenLang string
	tag := "v2.0"
	bannerEndsAt := "2026-12-01T00:00:00Z"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenLang = r.Header.Get("x-app-language")
		if r.Header.Get("Authorization") != "Bearer at-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"result": map[string]any{"data": map[string]any{
				"email": "user@example.invalid", "name": "User", "emailVerified": true, "language": "en",
			}}},
			{"result": map[string]any{"data": map[string]any{
				"enabled": true, "plan": "Pro", "status": "active",
			}}},
			{"result": map[string]any{"data": map[string]any{
				"items": []map[string]any{{
					"id":           "ann-1",
					"title":        "Maintenance",
					"summary":      "Planned maintenance",
					"content":      "Details in **Markdown**",
					"category":     "maintenance",
					"tag":          tag,
					"isBanner":     true,
					"bannerEndsAt": bannerEndsAt,
					"publishedAt":  "2026-11-22T00:00:00Z",
				}},
				"personal": []map[string]any{{
					"id":        "per-1",
					"kind":      "referral_reward",
					"data":      map[string]any{"amountCents": 500, "currency": "USD"},
					"createdAt": "2026-11-22T01:00:00Z",
				}},
				"unreadCount": 2,
			}}},
		})
	}))
	defer server.Close()

	overview, err := FetchAccountOverview(context.Background(), server.URL, "at-1", "zh_CN")
	if err != nil {
		t.Fatalf("FetchAccountOverview failed: %v", err)
	}
	if seenLang != "zh" {
		t.Errorf("x-app-language header: got %q, want %q", seenLang, "zh")
	}
	if len(overview.Announcements) != 1 || overview.Announcements[0].Content != "Details in **Markdown**" ||
		overview.Announcements[0].Tag == nil || *overview.Announcements[0].Tag != tag ||
		!overview.Announcements[0].IsBanner || overview.Announcements[0].BannerEndsAt == nil {
		t.Fatalf("unexpected announcement payload: %+v", overview.Announcements)
	}
	if len(overview.Personal) != 1 || overview.Personal[0].Kind != "referral_reward" {
		t.Fatalf("unexpected personal payload: %+v", overview.Personal)
	}
	if overview.UnreadCount != 2 {
		t.Errorf("unread count: got %d, want 2", overview.UnreadCount)
	}
}

func TestMarkNotificationMutations(t *testing.T) {
	var called []string
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Authorization") != "Bearer at-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		called = append(called, r.URL.Path)
		bodies = append(bodies, string(raw))
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "markAllRead") {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"result": map[string]any{"data": map[string]any{"ok": true, "marked": 3}}}})
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"result": map[string]any{"data": map[string]any{"ok": true}}}})
	}))
	defer server.Close()

	if err := MarkAnnouncementRead(context.Background(), server.URL, "at-1", "ann-1"); err != nil {
		t.Fatalf("MarkAnnouncementRead failed: %v", err)
	}
	if err := MarkPersonalNotificationRead(context.Background(), server.URL, "at-1", "per-1"); err != nil {
		t.Fatalf("MarkPersonalNotificationRead failed: %v", err)
	}
	marked, err := MarkAllNotificationsRead(context.Background(), server.URL, "at-1")
	if err != nil {
		t.Fatalf("MarkAllNotificationsRead failed: %v", err)
	}
	if marked != 3 {
		t.Errorf("marked count: got %d, want 3", marked)
	}
	if len(called) != 3 ||
		called[0] != "/api/trpc/user.notifications.markRead" ||
		called[1] != "/api/trpc/user.notifications.markPersonalRead" ||
		called[2] != "/api/trpc/user.notifications.markAllRead" {
		t.Fatalf("unexpected procedure paths: %+v", called)
	}
	if !strings.Contains(bodies[0], `"announcementId":"ann-1"`) || !strings.Contains(bodies[1], `"id":"per-1"`) {
		t.Fatalf("unexpected mutation bodies: %+v", bodies)
	}
}

func TestFetchWithRefreshPersistsAutoRefreshedToken(t *testing.T) {
	currentAccess := "at-1"
	currentRefresh := "rt-1"
	step := 1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/auth/oauth2/token"):
			_ = r.ParseForm()
			if r.FormValue("grant_type") != "refresh_token" || r.FormValue("refresh_token") != currentRefresh {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			step++
			currentAccess = fmt.Sprintf("at-%d", step)
			currentRefresh = fmt.Sprintf("rt-%d", step)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  currentAccess,
				"refresh_token": currentRefresh,
				"expires_in":    3600,
				"token_type":    "Bearer",
				"scope":         Scope,
			})
		case strings.Contains(r.URL.Path, "user.credentials.subscriptionLink"):
			if r.Header.Get("Authorization") != "Bearer "+currentAccess {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"result": map[string]any{
					"data": map[string]any{
						"subscriptionToken": "sub-auto",
						"fallbackDomains":   []string{},
					},
				},
			}})
		default:
			if r.Header.Get("Authorization") != "Bearer "+currentAccess {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"result": map[string]any{"data": map[string]any{
					"email": "user@example.invalid", "name": "User", "emailVerified": true, "language": "en",
				}}},
				{"result": map[string]any{"data": map[string]any{"enabled": false, "plan": "free"}}},
				{"result": map[string]any{"data": map[string]any{"items": []any{}, "personal": []any{}, "unreadCount": 0}}},
			})
		}
	}))
	defer server.Close()

	token := &oauth2.Token{
		AccessToken:  "at-1",
		RefreshToken: "rt-1",
		Expiry:       time.Now().Add(-time.Minute),
	}
	link, err := FetchSubscriptionLinkWithRefresh(context.Background(), server.URL, token)
	if err != nil {
		t.Fatalf("first call failed: %v", err)
	}
	if link.SubscriptionToken != "sub-auto" {
		t.Fatalf("unexpected link: %+v", link)
	}
	if token.AccessToken != "at-2" || token.RefreshToken != "rt-2" {
		t.Fatalf("auto-refreshed token not written back: %+v", token)
	}
	if !token.Expiry.After(time.Now()) {
		t.Fatalf("auto-refreshed expiry not propagated: %+v", token.Expiry)
	}

	// Expire again to verify the second call uses rt-2 (not the revoked rt-1).
	token.Expiry = time.Now().Add(-time.Minute)
	overview, err := FetchAccountOverviewWithRefresh(context.Background(), server.URL, token, "en")
	if err != nil {
		t.Fatalf("second call failed: %v", err)
	}
	if overview.Profile.Email != "user@example.invalid" {
		t.Fatalf("unexpected overview: %+v", overview)
	}
	if token.AccessToken != "at-3" || token.RefreshToken != "rt-3" {
		t.Fatalf("second rotated token not written back: %+v", token)
	}
}

func TestFetchWithRefreshPersistsRotatedTokenOnFetchFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/api/auth/oauth2/token") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "at-2",
				"refresh_token": "rt-2",
				"expires_in":    3600,
				"token_type":    "Bearer",
				"scope":         Scope,
			})
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	token := &oauth2.Token{
		AccessToken:  "at-1",
		RefreshToken: "rt-1",
		Expiry:       time.Now().Add(-time.Minute),
	}
	if _, err := FetchSubscriptionLinkWithRefresh(context.Background(), server.URL, token); err == nil {
		t.Fatal("expected error when tRPC returns 500")
	}
	if token.AccessToken != "at-2" || token.RefreshToken != "rt-2" {
		t.Fatalf("rotated token lost on fetch failure: %+v", token)
	}
}

func TestFetchWithRefreshTransientRefreshErrorNotUnauthorized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/api/auth/oauth2/token") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	token := &oauth2.Token{
		AccessToken:  "at-1",
		RefreshToken: "rt-1",
		Expiry:       time.Now().Add(time.Hour),
	}
	_, err := FetchSubscriptionLinkWithRefresh(context.Background(), server.URL, token)
	if err == nil {
		t.Fatal("expected error when refresh fails with 503")
	}
	if errors.Is(err, ErrUnauthorized) {
		t.Fatalf("transient 503 refresh failure must not wrap ErrUnauthorized: %v", err)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestTRPCAndRevokeHonorContextHTTPClient(t *testing.T) {
	var customHits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "subscriptionLink"):
			_ = json.NewEncoder(w).Encode([]map[string]any{{"result": map[string]any{"data": map[string]any{
				"subscriptionToken": "sub-ctx",
				"fallbackDomains":   []string{},
			}}}})
		case strings.Contains(r.URL.Path, "user.profile.me"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"result": map[string]any{"data": map[string]any{
					"email": "ctx@example.invalid", "name": "Ctx", "emailVerified": true, "language": "en",
				}}},
				{"result": map[string]any{"data": map[string]any{"enabled": false, "plan": "free"}}},
				{"result": map[string]any{"data": map[string]any{"items": []any{}, "personal": []any{}, "unreadCount": 0}}},
			})
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	customClient := &http.Client{
		Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			customHits++
			return http.DefaultTransport.RoundTrip(r)
		}),
	}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, customClient)

	link, err := FetchSubscriptionLink(ctx, server.URL, "at-1")
	if err != nil || link.SubscriptionToken != "sub-ctx" {
		t.Fatalf("FetchSubscriptionLink failed: %+v (%v)", link, err)
	}
	overview, err := FetchAccountOverview(ctx, server.URL, "at-1", "en")
	if err != nil || overview.Profile.Email != "ctx@example.invalid" {
		t.Fatalf("FetchAccountOverview failed: %+v (%v)", overview, err)
	}
	if err := RevokeToken(ctx, server.URL, "rt-1"); err != nil {
		t.Fatalf("RevokeToken failed: %v", err)
	}
	if customHits != 3 {
		t.Fatalf("expected custom HTTP client to handle all 3 calls, got %d", customHits)
	}
}
