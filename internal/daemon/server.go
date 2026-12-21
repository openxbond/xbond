package daemon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openxbond/xbond/internal/account"
	"github.com/openxbond/xbond/internal/daemon/service"
	"github.com/openxbond/xbond/internal/diag"
	"github.com/openxbond/xbond/internal/engine"
	"github.com/openxbond/xbond/internal/platform/httplocal"
	"github.com/openxbond/xbond/internal/platform/paths"
	"github.com/openxbond/xbond/internal/platform/sysproxy"
	"github.com/openxbond/xbond/internal/sub"
	"github.com/openxbond/xbond/internal/telemetry"
)

type Server struct {
	httpServer *http.Server
	listener   net.Listener
	token      string
	addr       string

	engineMgr *engine.Manager
	subMgr    *sub.Manager
	runtime   *runtimeController
	account   *accountController
	// delegate drives the layered-privilege client side (user-session
	// daemons): TUN takeover applied by the machine-scoped daemon.
	delegate *delegateManager

	// Delegated apply state served over the privileged transport. applyMu
	// guards the published state and the single-worker queue; applyExecMu
	// serializes a background Reload against Stop so a stopped service cannot
	// be revived by a queued apply.
	applyMu      sync.Mutex
	applyExecMu  sync.Mutex
	applyState   string
	applyError   string
	applyGen     uint64
	applyWorker  bool
	applyPending *delegatedApplyRequest
	// remoteReload is a test seam; production runs engineMgr.Reload.
	remoteReload func(config []byte, selections map[string]string) error

	// System-scope only: the machine-scoped daemon additionally serves its
	// delegation endpoints on the privileged transport (pipe / socket).
	systemScope  bool
	privileged   net.Listener
	remoteServer *http.Server

	webDir          string
	subscriptionURL string
	lifecycle       context.Context
	cancelLifecycle context.CancelFunc
	autostart       bool
	autoConnect     bool
	container       bool
	secretRequired  bool
	done            chan struct{}
	// shutdownCh is closed when a LocalAPI client asked the daemon to exit
	// (service stop); the daemon main loop watches it beside OS signals.
	shutdownCh   chan struct{}
	shutdownOnce sync.Once
	stopOnce     sync.Once
	stopErr      error
	lock         *instanceLock
	// Dev knob (XBOND_LOCALAPI_TRACE=1): per-request latency log to stderr.
	trace bool
}

// NewServer builds the per-user control service.
func NewServer(addr string, webDir string) (*Server, error) {
	return newServer(addr, webDir, false)
}

// NewSystemServer builds the machine-scoped daemon: the same LocalAPI on its
// fixed listen, plus the delegation endpoints on the privileged transport
// whose caller identity the transport itself verifies.
func NewSystemServer(addr string, webDir string) (*Server, error) {
	return newServer(addr, webDir, true)
}

func newServer(addr string, webDir string, systemScope bool) (*Server, error) {
	trace := os.Getenv("XBOND_LOCALAPI_TRACE") == "1"
	autostart := os.Getenv("XBOND_AUTOSTART") == "1"
	var subscriptionURL string
	if autostart {
		var err error
		subscriptionURL, err = dockerSubscriptionURL(os.Getenv("SUB_URL"))
		if err != nil {
			return nil, err
		}
	}
	// The lock must exist before proxy recovery and discovery-file writes:
	// a second instance must never fight over ports, system proxy, or the
	// credential files.
	lock, err := acquireInstanceLock(paths.DataDir())
	if err != nil {
		return nil, err
	}

	started := false
	defer func() {
		if !started {
			lock.Release()
		}
	}()
	if err := paths.EnsureDirs(); err != nil {
		return nil, err
	}
	// Pre-create the install beacon so update checks (which read the file
	// directly, without the daemon) count installs that never subscribe.
	_ = telemetry.InstallID()

	if err := sysproxy.AutoRecoverOnStartup(); err != nil {
		return nil, err
	}

	prefs, err := LoadPreferences()
	if err != nil {
		return nil, err
	}

	subMgr, err := sub.NewManager()
	if err != nil {
		return nil, err
	}
	autoConnect := shouldAutoConnect(systemScope, prefs, subMgr.ActiveID() != "")
	// Before anything can apply a runtime config: stored sing-box JSON
	// sources must become the canonical Clash YAML the mihomo core expects.
	subMgr.MigrateLegacySources()

	configuredSecret := strings.TrimSpace(os.Getenv("XBOND_SECRET"))
	secretRequired := configuredSecret != ""
	token := configuredSecret
	if !secretRequired {
		tokenBytes := make([]byte, 16)
		_, _ = rand.Read(tokenBytes)
		token = hex.EncodeToString(tokenBytes)
	}

	core := engine.NewManager(1000)
	if systemScope {
		core.EnablePortHandoff()
	}
	s := &Server{
		token:           token,
		engineMgr:       core,
		subMgr:          subMgr,
		runtime:         newRuntimeController(core, subMgr, prefs),
		webDir:          webDir,
		done:            make(chan struct{}),
		shutdownCh:      make(chan struct{}),
		lock:            lock,
		systemScope:     systemScope,
		trace:           trace,
		subscriptionURL: subscriptionURL,
		autostart:       autostart,
		autoConnect:     autoConnect,
		container:       os.Getenv("XBOND_DASHBOARD_LISTEN") != "",
		secretRequired:  secretRequired,
	}
	s.runtime.fixedDeployment = s.container

	if s.webDir == "" {
		s.webDir = "dist"
	}

	if addr == "" {
		addr = "127.0.0.1:0"
	}

	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s.lifecycle, s.cancelLifecycle = context.WithCancel(context.Background())
	accountMgr := account.NewManager(paths.AccountSessionPath())
	accountMgr.SetHTTPClient(newCloudHTTPClient(s.runtime.LocalProxyURL))
	s.account = newAccountController(
		accountMgr,
		s.bindCredentials,
		s.runtime.LogoutAccount,
		s.activeXBondSub,
	)

	s.listener = l
	s.addr = l.Addr().String()

	mux := http.NewServeMux()
	s.registerRoutes(mux)

	handler := http.Handler(mux)
	if !s.secretRequired {
		handler = httplocal.Guard(mux)
	}
	s.httpServer = &http.Server{
		Handler: handler,
	}

	if systemScope {
		remoteMux := http.NewServeMux()
		s.registerRemoteRoutes(remoteMux)
		s.remoteServer = &http.Server{Handler: remoteMux}
		if s.privileged, err = listenPrivileged(); err != nil {
			// The TCP LocalAPI still serves diagnostics; only delegation is
			// unavailable, and delegators report that honestly.
			core.RingLog().Append(engine.LogLevelError, fmt.Sprintf("privileged transport unavailable: %v", err))
			s.privileged = nil
		}
	} else {
		s.delegate = newDelegateManager(core.RingLog())
		s.runtime.delegate = s.delegate
	}

	_ = os.WriteFile(paths.LocalAPITokenPath(), []byte(token), 0o600)
	_ = os.WriteFile(paths.LocalAPIAddrPath(), []byte(s.addr), 0o600)

	started = true
	return s, nil
}

func (s *Server) Addr() string {
	return s.addr
}

func (s *Server) Token() string {
	return s.token
}

func (s *Server) Start() error {
	if s.autostart || s.autoConnect {
		go s.runAutostart(s.lifecycle)
	}
	go s.runScheduledUpdates()
	if s.delegate != nil {
		go s.runDelegateReconciler()
	}
	if s.privileged != nil && s.remoteServer != nil {
		go func() {
			if err := s.remoteServer.Serve(s.privileged); err != nil && err != http.ErrServerClosed {
				fmt.Printf("privileged transport failed: %v\n", err)
			}
		}()
	}
	return s.httpServer.Serve(s.listener)
}

// ShutdownRequested is closed when a LocalAPI client asked the daemon to exit.
func (s *Server) ShutdownRequested() <-chan struct{} {
	return s.shutdownCh
}

func (s *Server) Stop(ctx context.Context) error {
	s.stopOnce.Do(func() {
		close(s.done)
		defer s.lock.Release()

		s.cancelLifecycle()
		s.account.cancelPending(false)
		_, runtimeErr := s.runtime.Down()

		_ = os.Remove(paths.LocalAPITokenPath())
		_ = os.Remove(paths.LocalAPIAddrPath())

		var remoteErr error
		if s.remoteServer != nil {
			remoteErr = s.remoteServer.Shutdown(ctx)
		}
		// The runtime teardown already happened above: a listener that
		// cannot drain in-flight requests within the deadline is closed
		// hard instead of reporting failure — the process is exiting, and a
		// failure exit code makes the supervisors (Restart=on-failure /
		// SuccessfulExit=false / SCM recovery) restart the daemon the user
		// just stopped.
		_ = s.httpServer.Shutdown(ctx)
		s.stopErr = errors.Join(runtimeErr, remoteErr)
	})
	return s.stopErr
}

func (s *Server) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-XBond-Token")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		token := r.Header.Get("X-XBond-Token")
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) != 1 {
			http.Error(w, `{"error": "unauthorized"}`, http.StatusUnauthorized)
			return
		}
		if s.trace {
			start := time.Now()
			next(w, r)
			log.Printf("TRACE %s %s remote=%s dur=%s", r.Method, r.URL.RequestURI(), r.RemoteAddr, time.Since(start))
			return
		}
		next(w, r)
	}
}

// coreStatus reports the engine state of wherever the takeover runs: the
// machine session's core while delegated, the local one otherwise.
func (s *Server) coreStatus() engine.EngineStatus {
	if s.runtime.Delegated() && s.delegate != nil {
		if status, alive := s.delegate.Status(); alive {
			return status
		}
	}
	return s.engineMgr.Status()
}

// coreClient addresses the running core's clash API. The delegated core
// binds the same loopback controller port the local one would, so clients
// never learn where the core actually runs.
func (s *Server) coreClient() *engine.ClashClient {
	if s.runtime.Delegated() && s.delegate != nil {
		if client := s.delegate.ClashClient(); client != nil {
			return client
		}
	}
	return s.engineMgr.Client()
}

func (s *Server) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc(controllerProxyPath, s.handleControllerProxy)
	mux.HandleFunc("/localapi/v0/status", s.authMiddleware(s.handleStatus))
	mux.HandleFunc("/localapi/v0/up", s.authMiddleware(s.handleUp))
	mux.HandleFunc("/localapi/v0/down", s.authMiddleware(s.handleDown))
	mux.HandleFunc("/localapi/v0/restart", s.authMiddleware(s.handleRestart))
	mux.HandleFunc("/localapi/v0/mode", s.authMiddleware(s.handleMode))
	mux.HandleFunc("/localapi/v0/log-level", s.authMiddleware(s.handleLogLevel))
	mux.HandleFunc("/localapi/v0/sysproxy/reassert", s.authMiddleware(s.handleSysproxyReassert))
	mux.HandleFunc("/localapi/v0/sysproxy/release", s.authMiddleware(s.handleSysproxyRelease))

	mux.HandleFunc("/localapi/v0/login", s.authMiddleware(s.handleLogin))
	mux.HandleFunc("/localapi/v0/logout", s.authMiddleware(s.handleLogout))
	mux.HandleFunc("/localapi/v0/account", s.authMiddleware(s.handleAccountStatus))
	mux.HandleFunc("/localapi/v0/account/login", s.authMiddleware(s.handleAccountLogin))
	mux.HandleFunc("/localapi/v0/account/logout", s.authMiddleware(s.handleAccountLogout))
	mux.HandleFunc("/localapi/v0/account/refresh", s.authMiddleware(s.handleAccountRefresh))
	mux.HandleFunc("/localapi/v0/account/sync", s.authMiddleware(s.handleAccountSync))
	mux.HandleFunc("/localapi/v0/account/notifications/read", s.authMiddleware(s.handleAccountNotificationsRead))
	mux.HandleFunc("/localapi/v0/account/notifications/read-all", s.authMiddleware(s.handleAccountNotificationsReadAll))
	mux.HandleFunc("/localapi/v0/account/cancel", s.authMiddleware(s.handleAccountCancel))
	mux.HandleFunc("/localapi/v0/account/callback", s.authMiddleware(s.handleAccountCallback))

	mux.HandleFunc("/localapi/v0/subs", s.authMiddleware(s.handleSubs))
	mux.HandleFunc("/localapi/v0/subs/use", s.authMiddleware(s.handleSubUse))
	mux.HandleFunc("/localapi/v0/subs/update", s.authMiddleware(s.handleSubUpdate))
	mux.HandleFunc("/localapi/v0/subs/override", s.authMiddleware(s.handleSubOverride))
	mux.HandleFunc("/localapi/v0/subs/policies", s.authMiddleware(s.handleSubPolicies))
	mux.HandleFunc("/localapi/v0/subs/versions", s.authMiddleware(s.handleSubVersions))
	mux.HandleFunc("/localapi/v0/subs/rollback", s.authMiddleware(s.handleSubRollback))
	mux.HandleFunc("/localapi/v0/subs/source", s.authMiddleware(s.handleSubSource))
	mux.HandleFunc("/localapi/v0/subs/url", s.authMiddleware(s.handleSubURL))
	mux.HandleFunc("/localapi/v0/subs/unpin", s.authMiddleware(s.handleSubUnpin))
	mux.HandleFunc("/localapi/v0/subs/progress", s.authMiddleware(s.handleSubsProgress))
	mux.HandleFunc("/localapi/v0/profiles", s.authMiddleware(s.handleProfiles))

	mux.HandleFunc("/localapi/v0/nodes", s.authMiddleware(s.handleNodes))
	mux.HandleFunc("/localapi/v0/nodes/select", s.authMiddleware(s.handleNodeSelect))
	mux.HandleFunc("/localapi/v0/nodes/test", s.authMiddleware(s.handleNodeTest))

	mux.HandleFunc("/localapi/v0/connections", s.authMiddleware(s.handleConnections))
	mux.HandleFunc("/localapi/v0/rules", s.authMiddleware(s.handleRules))
	mux.HandleFunc("/localapi/v0/rules/page", s.authMiddleware(s.handleRulesPage))
	mux.HandleFunc("/localapi/v0/dns/query", s.authMiddleware(s.handleDNSQuery))
	mux.HandleFunc("/localapi/v0/dns/flush", s.authMiddleware(s.handleDNSFlush))
	mux.HandleFunc("/localapi/v0/logs", s.authMiddleware(s.handleLogs))

	mux.HandleFunc("/localapi/v0/doctor", s.authMiddleware(s.handleDoctor))
	mux.HandleFunc("/localapi/v0/bugreport", s.authMiddleware(s.handleBugReport))
	mux.HandleFunc("/localapi/v0/shutdown", s.authMiddleware(s.handleShutdown))
	mux.HandleFunc("/localapi/v0/service/install", s.authMiddleware(s.handleServiceInstall))
	mux.HandleFunc("/localapi/v0/service/uninstall", s.authMiddleware(s.handleServiceUninstall))

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	// Web UI static files
	mux.HandleFunc("/", s.handleWeb)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	prefs := s.runtime.Preferences()

	status := s.coreStatus()
	var threeTier diag.ThreeTierStatus
	var drift SystemProxyDriftStatus
	// light=1 keeps readiness probes and polling loops off the network: the
	// full evaluation runs DNS and egress checks, which is doctor's job. It
	// also skips the host proxy read — the tray neither judges drift nor
	// consumes the system proxy.
	if r.URL.Query().Get("light") != "1" {
		proxySnap, proxyErr := s.runtime.SampleSystemProxy()
		threeTier = diag.EvaluateThreeTier(ctx, s.coreClient(), status, prefs.TakeoverMode, prefs.RoutingMode, prefs.MixedPort, proxySnap, proxyErr)
		drift = s.runtime.SystemProxyDrift(proxySnap, proxyErr)
	}

	var activeSub *sub.SubscriptionMeta
	if s.subMgr.ActiveID() != "" {
		activeSub, _ = s.subMgr.Get(s.subMgr.ActiveID())
	}

	response := map[string]any{
		"engine":           status,
		"preferences":      prefs,
		"threeTier":        threeTier,
		"systemProxyDrift": drift,
		"activeSub":        activeSub,
		"capabilities":     tunCapability(s.delegate),
		"rulePaging":       true,
		"container":        s.container,
	}

	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleUp(w http.ResponseWriter, r *http.Request) {
	var options runtimeOptions
	if !decodeRuntimeRequest(w, r, &options) {
		return
	}
	if err := s.runtime.Up(r.Context(), options); err != nil {
		writeRuntimeError(w, err)
		return
	}
	s.recordTakeoverIntent(takeoverIntentConnected)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.coreStatus(), "preferences": s.runtime.Preferences()})
}

func (s *Server) handleDown(w http.ResponseWriter, r *http.Request) {
	stopped, err := s.runtime.Down()
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	s.recordTakeoverIntent(takeoverIntentDisconnected)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stopped": stopped})
}

func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	if err := s.runtime.Restart(r.Context()); err != nil {
		writeRuntimeError(w, err)
		return
	}
	s.recordTakeoverIntent(takeoverIntentConnected)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.coreStatus(), "preferences": s.runtime.Preferences()})
}

// recordTakeoverIntent persists the explicit connect/disconnect that just
// succeeded. The LocalAPI endpoints are the only user-action surface: the
// shutdown and stop paths tear the runtime down without expressing intent,
// which is exactly what lets a reboot restore a connection.
func (s *Server) recordTakeoverIntent(intent takeoverIntent) {
	if err := recordTakeoverIntent(intent); err != nil {
		s.engineMgr.RingLog().Append(engine.LogLevelError, "record takeover intent: "+err.Error())
	}
}

func (s *Server) handleMode(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, s.runtime.Preferences())
		return
	}
	var options runtimeOptions
	if !decodeRuntimeRequest(w, r, &options) {
		return
	}
	if err := s.runtime.Configure(r.Context(), options); err != nil {
		writeRuntimeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "preferences": s.runtime.Preferences()})
}

// handleLogLevel switches the core log level. mihomo cores switch live;
// sing-box cores cannot (their clash API drops the level PATCH), so the
// runtime falls back to applying it through the derived config on a reload.
func (s *Server) handleLogLevel(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{"logLevel": s.runtime.Preferences().LogLevel})
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	var body struct {
		Level string `json:"level"`
	}
	if !decodeRuntimeRequest(w, r, &body) {
		return
	}
	if body.Level == "" {
		writeError(w, http.StatusBadRequest, "missing level")
		return
	}
	if !engine.IsKnownLogLevel(body.Level) {
		writeError(w, http.StatusBadRequest, "unknown log level")
		return
	}
	level := engine.CanonicalLogLevel(body.Level)
	if err := s.runtime.Configure(r.Context(), runtimeOptions{LogLevel: &level}); err != nil {
		writeRuntimeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "logLevel": s.runtime.Preferences().LogLevel})
}

// handleSysproxyReassert rewrites our listener address into the host proxy
// settings after an external change, without touching the running core.
func (s *Server) handleSysproxyReassert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST only"})
		return
	}
	if err := s.runtime.ReassertSystemProxy(); err != nil {
		writeRuntimeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "preferences": s.runtime.Preferences()})
}

// handleSysproxyRelease drops the takeover claim without touching the host
// proxy settings, so an external change is left exactly as its owner wrote it.
func (s *Server) handleSysproxyRelease(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST only"})
		return
	}
	if err := s.runtime.ReleaseSystemProxy(); err != nil {
		writeRuntimeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "preferences": s.runtime.Preferences()})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token               string   `json:"token"`
		Origin              string   `json:"origin"`
		FallbackOrigins     []string `json:"fallbackOrigins"`
		Protocol            string   `json:"protocol"`
		Lang                string   `json:"lang"`
		Name                string   `json:"name"`
		URLOrFile           string   `json:"urlOrFile"`
		Content             string   `json:"content"`
		UpdateIntervalHours *int     `json:"updateIntervalHours"`
		Use                 *bool    `json:"use"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	meta, updateErrMsg, err := s.bindSubscription(
		r.Context(),
		req.Token,
		req.Origin,
		req.FallbackOrigins,
		req.Protocol,
		req.Lang,
		req.Name,
		req.URLOrFile,
		req.Content,
		req.UpdateIntervalHours,
		req.Use == nil || *req.Use,
	)
	if err != nil {
		var bindErr *bindError
		if errors.As(err, &bindErr) && !bindErr.input {
			writeRuntimeError(w, err)
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "meta": meta, "updateError": updateErrMsg})
}

type bindError struct {
	err   error
	input bool
}

func (e *bindError) Error() string { return e.err.Error() }
func (e *bindError) Unwrap() error { return e.err }

// bindSubscription adds or updates a subscription and applies its initial
// config. A fetch failure is reported through updateErrMsg, not as an error:
// the credentials stay saved so a later update can retry.
func (s *Server) bindSubscription(
	ctx context.Context,
	token, origin string,
	fallbackOrigins []string,
	protocol, lang, name, urlOrFile, content string,
	updateIntervalHours *int,
	activate bool,
) (*sub.SubscriptionMeta, string, error) {
	if token == "" && urlOrFile == "" && content == "" {
		return nil, "", &bindError{err: errors.New("must provide token, content or urlOrFile"), input: true}
	}
	if updateIntervalHours != nil {
		if err := sub.ValidateUpdateInterval(*updateIntervalHours); err != nil {
			return nil, "", &bindError{err: err, input: true}
		}
	}
	if token != "" && name == "" {
		for _, item := range s.subMgr.List() {
			if item.Type == sub.SubTypeXBond && item.Token == token {
				name = item.Name
				break
			}
		}
	}

	var meta *sub.SubscriptionMeta
	var err error
	switch {
	case token != "":
		meta, err = s.subMgr.AddXBond(token, origin, fallbackOrigins, protocol, lang, name, 24, false)
	case content != "":
		meta, err = s.subMgr.AddUniversalContent(content, name, 24, false)
	default:
		meta, err = s.subMgr.AddUniversal(urlOrFile, name, 24, false)
	}
	if err != nil {
		return nil, "", &bindError{err: err, input: true}
	}

	finalMeta := meta
	if updateIntervalHours != nil || (token == "" && content == "" && (strings.HasPrefix(urlOrFile, "https://") || strings.HasPrefix(urlOrFile, "http://"))) {
		hours := 24
		if updateIntervalHours != nil {
			hours = *updateIntervalHours
		}
		if err := s.subMgr.SetUpdateSchedule(meta.ID, hours); err != nil {
			return nil, "", err
		}
		finalMeta, err = s.subMgr.Get(meta.ID)
		if err != nil {
			return nil, "", err
		}
	}
	res, updateErr := s.runtime.Update(ctx, meta.ID, true, nil)
	updateErrMsg := ""
	if updateErr != nil {
		updateErrMsg = updateErr.Error()
	} else if res != nil && res.Meta != nil {
		finalMeta = res.Meta
		if activate {
			if err := s.useImported(ctx, meta.ID); err != nil {
				return finalMeta, updateErrMsg, &bindError{err: err, input: false}
			}
		}
	}
	return finalMeta, updateErrMsg, nil
}

func (s *Server) bindCredentials(
	ctx context.Context,
	credentials *account.Credentials,
	options accountBindOptions,
) (*sub.SubscriptionMeta, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	issuer := credentials.Issuer
	if issuer == "" {
		issuer = credentials.Origin
	}
	meta, err := s.subMgr.BindAccount(credentials.SubscriptionToken, issuer, credentials.Origin, credentials.FallbackOrigins, options.Protocol, options.Lang, options.Name)
	if err != nil {
		return nil, "", err
	}
	result, err := s.runtime.Update(ctx, meta.ID, true, nil)
	if err != nil {
		return meta, err.Error(), nil
	}
	if options.Use {
		if err := s.useImported(ctx, meta.ID); err != nil {
			return result.Meta, "", &bindError{err: err, input: false}
		}
	}
	return result.Meta, "", nil
}

func (s *Server) activeXBondSub() *sub.SubscriptionMeta {
	activeID := s.subMgr.ActiveID()
	var first *sub.SubscriptionMeta
	for _, item := range s.subMgr.List() {
		if item.Type != sub.SubTypeXBond || item.AccountIssuer == "" {
			continue
		}
		copy := item
		if item.ID == activeID {
			return &copy
		}
		if first == nil {
			first = &copy
		}
	}
	return first
}

// handleSubsProgress exposes the in-flight subscription download so clients
// blocked on login/update can render progress instead of a silent wait.
func (s *Server) handleSubsProgress(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, s.subMgr.Progress())
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	removed, err := s.account.logout(r.Context())
	if err != nil {
		writeRuntimeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "loggedOut": true, "removed": removed})
}

func (s *Server) handleSubs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPatch:
		var req struct {
			ID                  string `json:"id"`
			Name                string `json:"name"`
			UpdateChannel       string `json:"updateChannel"`
			UpdateProxy         string `json:"updateProxy"`
			UpdateIntervalHours *int   `json:"updateIntervalHours"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid subscription patch request")
			return
		}
		if req.Name != "" {
			if err := s.subMgr.Rename(req.ID, req.Name); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		if req.UpdateChannel != "" {
			if err := s.subMgr.SetUpdateChannel(req.ID, req.UpdateChannel, req.UpdateProxy); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		if req.UpdateIntervalHours != nil {
			if err := s.subMgr.SetUpdateSchedule(req.ID, *req.UpdateIntervalHours); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case http.MethodGet:
		list := s.subMgr.List()
		activeID := s.subMgr.ActiveID()
		writeJSON(w, http.StatusOK, map[string]any{"activeId": activeID, "subscriptions": list})

	case http.MethodPost:
		var req struct {
			Type            sub.SubscriptionType `json:"type"`
			Token           string               `json:"token"`
			Origin          string               `json:"origin"`
			FallbackOrigins []string             `json:"fallbackOrigins"`
			Protocol        string               `json:"protocol"`
			Lang            string               `json:"lang"`
			Name            string               `json:"name"`
			URLOrFile       string               `json:"urlOrFile"`
			IntervalHours   int                  `json:"intervalHours"`
			Use             bool                 `json:"use"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}

		var meta *sub.SubscriptionMeta
		var err error
		if req.Type == sub.SubTypeXBond || req.Token != "" {
			// XBond subscriptions come from the login/bind flow, which owns
			// the OAuth session; the generic import path stays universal.
			writeError(w, http.StatusBadRequest, "XBond subscriptions are added through the login flow")
			return
		}
		meta, err = s.subMgr.AddUniversal(req.URLOrFile, req.Name, req.IntervalHours, false)

		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}

		// Initial update. The response spells out every side effect —
		// activation, whether the running core switched, and a failed
		// initial fetch — so the CLI can report what actually happened.
		res, updateErr := s.runtime.Update(r.Context(), meta.ID, true, nil)
		updateErrMsg := ""
		if updateErr != nil {
			updateErrMsg = updateErr.Error()
			// Saving a source is not activation: even a stopped core must
			// wait for successful conversion and validation before using it.
			writeJSON(w, http.StatusOK, map[string]any{"meta": meta, "activated": false, "reloaded": false, "updateError": updateErrMsg})
			return
		}
		activated := false
		reloaded := false
		if req.Use {
			if err := s.runtime.Use(r.Context(), meta.ID); err != nil {
				writeRuntimeError(w, err)
				return
			}
			activated = true
			reloaded = s.runtime.engine.IsRunning()
		}
		if res != nil && res.Meta != nil {
			meta = res.Meta
		}

		writeJSON(w, http.StatusOK, map[string]any{"meta": meta, "activated": activated, "reloaded": reloaded, "updateError": updateErrMsg})

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			writeError(w, http.StatusBadRequest, "missing subscription id")
			return
		}
		if err := s.runtime.Remove(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": id})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleSubUse(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID string `json:"id"`
	}
	if !decodeRuntimeRequest(w, r, &request) {
		return
	}
	if request.ID == "" {
		writeError(w, http.StatusBadRequest, "missing subscription id")
		return
	}
	if err := s.runtime.Use(r.Context(), request.ID); err != nil {
		writeRuntimeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "activeId": s.subMgr.ActiveID()})
}

// handleSubOverride reads (GET) or saves (PUT/POST) a subscription's
// structured local override. Saving validates the merged document against
// the stored source, so a conflicting override is rejected up front; when
// the subscription is active and the core runs, the change re-applies
// immediately.
func (s *Server) handleSubOverride(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		id := r.URL.Query().Get("id")
		if id == "" {
			writeError(w, http.StatusBadRequest, "missing subscription id")
			return
		}
		override, err := s.subMgr.Override(id)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if override == nil {
			override = &engine.SubscriptionOverride{}
		}
		writeJSON(w, http.StatusOK, override)
	case http.MethodPut, http.MethodPost:
		var request struct {
			ID     string              `json:"id"`
			Groups []engine.RuleGroup  `json:"groups"`
			DNS    *engine.DNSOverride `json:"dns"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid override request")
			return
		}
		if request.ID == "" {
			writeError(w, http.StatusBadRequest, "missing subscription id")
			return
		}
		override := &engine.SubscriptionOverride{
			Groups: request.Groups,
			DNS:    request.DNS,
		}
		if err := s.subMgr.SetOverride(request.ID, override); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if s.subMgr.ActiveID() == request.ID && s.engineMgr.IsRunning() {
			if err := s.runtime.Configure(r.Context(), runtimeOptions{}); err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleSubPolicies lists the routing targets one subscription offers for
// custom rule groups: its own nodes/groups (or outbounds) plus DIRECT and
// REJECT. The UI offers exactly this list, so a saved target always passes
// the save-time check.
func (s *Server) handleSubPolicies(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing subscription id")
		return
	}
	if _, err := s.subMgr.Get(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	source, err := os.ReadFile(paths.SubSourcePath(id))
	if err != nil {
		writeError(w, http.StatusBadRequest, "no downloaded source; update the subscription first")
		return
	}
	format, policies, err := engine.ListPolicies(source)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "format": string(format), "policies": policies})
}

// handleProfiles provides a unified RESTful endpoint for profile listing and adding.
func (s *Server) handleProfiles(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		list := s.subMgr.List()
		activeID := s.subMgr.ActiveID()
		writeJSON(w, http.StatusOK, map[string]any{
			"activeProfileId": activeID,
			"activeId":        activeID,
			"profiles":        list,
			"subscriptions":   list,
		})
	case http.MethodPost:
		var req struct {
			Kind          sub.ProfileKind `json:"kind"`
			Name          string          `json:"name"`
			URL           string          `json:"url"`
			Content       string          `json:"content"`
			IntervalHours int             `json:"intervalHours"`
			Use           bool            `json:"use"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		var meta *sub.SubscriptionMeta
		var err error
		if req.Kind == sub.KindInline || req.Content != "" {
			meta, err = s.subMgr.AddUniversalContent(req.Content, req.Name, 0, false)
		} else {
			meta, err = s.subMgr.AddUniversal(req.URL, req.Name, req.IntervalHours, false)
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, updateErr := s.runtime.Update(r.Context(), meta.ID, true, nil)
		updateErrMsg := ""
		if updateErr != nil {
			updateErrMsg = updateErr.Error()
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":          false,
				"meta":        meta,
				"profile":     meta,
				"activated":   false,
				"updateError": updateErrMsg,
			})
			return
		}
		activated := false
		if req.Use {
			if err := s.runtime.Use(r.Context(), meta.ID); err != nil {
				writeRuntimeError(w, err)
				return
			}
			activated = true
		}
		if res != nil && res.Meta != nil {
			meta = res.Meta
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"meta":        meta,
			"profile":     meta,
			"activated":   activated,
			"updateError": updateErrMsg,
		})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleSubVersions lists the stored previous source versions of a
// subscription, newest first.
func (s *Server) handleSubVersions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing subscription id")
		return
	}
	versions, err := s.subMgr.Versions(id)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": versions})
}

// handleSubRollback restores the newest previous source version of a
// subscription. The rollback is at the source layer — override and
// daemon-owned derivation stay applied. When the subscription is active and
// the core runs, the restored source re-applies immediately.
func (s *Server) handleSubRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var request struct {
		ID string `json:"id"`
	}
	if !decodeRuntimeRequest(w, r, &request) {
		return
	}
	if request.ID == "" {
		writeError(w, http.StatusBadRequest, "missing subscription id")
		return
	}
	meta, err := s.subMgr.Rollback(request.ID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.subMgr.ActiveID() == request.ID && s.engineMgr.IsRunning() {
		if err := s.runtime.Configure(r.Context(), runtimeOptions{}); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "meta": meta})
}

func (s *Server) handleSubUpdate(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID       string `json:"id"`
		Force    bool   `json:"force"`
		ViaProxy *bool  `json:"viaProxy"`
		All      bool   `json:"all"`
	}
	if !decodeRuntimeRequest(w, r, &request) {
		return
	}
	if request.All {
		// Always 200: a batch keeps every per-item outcome (results and
		// failures) instead of collapsing partial failure into one error
		// status. The caller decides what a failure rate means.
		result := sub.BatchUpdateResult{
			Results:  make([]sub.UpdateResult, 0),
			Failures: make([]sub.UpdateFailure, 0),
		}
		for _, item := range s.subMgr.List() {
			res, err := s.runtime.Update(r.Context(), item.ID, request.Force, request.ViaProxy)
			if res != nil {
				result.Results = append(result.Results, *res)
			}
			if err != nil {
				result.Failures = append(result.Failures, sub.UpdateFailure{ID: item.ID, Name: item.Name, Error: err.Error()})
			}
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	result, err := s.runtime.Update(r.Context(), request.ID, request.Force, request.ViaProxy)
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	if s.coreClient() == nil {
		writeError(w, http.StatusServiceUnavailable, "engine is not running")
		return
	}

	proxies, err := s.coreClient().GetProxies(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, proxies)
}

func (s *Server) handleNodeSelect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group string `json:"group"`
		Node  string `json:"node"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if s.coreClient() == nil {
		writeError(w, http.StatusServiceUnavailable, "engine is not running")
		return
	}

	if err := s.coreClient().SelectNode(r.Context(), req.Group, req.Node); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Persist to current active subscription's saved selections
	if activeID := s.subMgr.ActiveID(); activeID != "" {
		_ = s.subMgr.SaveSelection(activeID, req.Group, req.Node)
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "group": req.Group, "node": req.Node})
}

func (s *Server) handleNodeTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Node      string `json:"node"`
		URL       string `json:"url"`
		TimeoutMs int    `json:"timeoutMs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if s.coreClient() == nil {
		writeError(w, http.StatusServiceUnavailable, "engine is not running")
		return
	}

	delay, err := s.coreClient().TestDelay(r.Context(), req.Node, req.URL, req.TimeoutMs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"node": req.Node, "delay": delay})
}

func (s *Server) handleConnections(w http.ResponseWriter, r *http.Request) {
	if s.coreClient() == nil {
		writeError(w, http.StatusServiceUnavailable, "engine is not running")
		return
	}

	switch r.Method {
	case http.MethodGet:
		conns, err := s.coreClient().GetConnections(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, conns)

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" || id == "all" {
			_ = s.coreClient().CloseAllConnections(r.Context())
		} else {
			_ = s.coreClient().CloseConnection(r.Context(), id)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (s *Server) handleRules(w http.ResponseWriter, r *http.Request) {
	if s.coreClient() == nil {
		writeError(w, http.StatusServiceUnavailable, "engine is not running")
		return
	}

	rules, err := s.coreClient().GetRules(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

func (s *Server) handleRulesPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	params := r.URL.Query()
	query := engine.RuleQuery{
		Limit:        50,
		Search:       params.Get("q"),
		MatchType:    params.Get("matchType"),
		MatchPayload: params.Get("matchPayload"),
	}
	if params.Has("offset") {
		offset, err := strconv.Atoi(params.Get("offset"))
		if err != nil || offset < 0 {
			writeError(w, http.StatusBadRequest, "invalid rule offset")
			return
		}
		query.Offset = offset
	}
	if params.Has("limit") {
		limit, err := strconv.Atoi(params.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			writeError(w, http.StatusBadRequest, "invalid rule limit")
			return
		}
		query.Limit = limit
	}
	// The delegated core's rules live in the machine session; a local-only
	// read would 503 exactly while the user is connected (same shape as
	// handleLogs).
	if s.runtime.Delegated() && s.delegate != nil {
		page, err := s.delegate.RulesPage(query)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, fmt.Sprintf("delegated rules unavailable: %v", err))
			return
		}
		writeJSON(w, http.StatusOK, page)
		return
	}
	page, ok := s.engineMgr.RulesPage(query)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "engine is not running")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// ruleQueryFromRequest parses the shared rules-page query parameters for
// both the LocalAPI handler and the privileged remote/rules endpoint.
func ruleQueryFromRequest(r *http.Request) (engine.RuleQuery, error) {
	params := r.URL.Query()
	query := engine.RuleQuery{
		Limit:        50,
		Search:       params.Get("q"),
		MatchType:    params.Get("matchType"),
		MatchPayload: params.Get("matchPayload"),
	}
	if params.Has("offset") {
		offset, err := strconv.Atoi(params.Get("offset"))
		if err != nil || offset < 0 {
			return query, errors.New("invalid rule offset")
		}
		query.Offset = offset
	}
	if params.Has("limit") {
		limit, err := strconv.Atoi(params.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return query, errors.New("invalid rule limit")
		}
		query.Limit = limit
	}
	return query, nil
}

func (s *Server) handleDNSQuery(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Domain string `json:"domain"`
		Type   string `json:"type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if s.coreClient() == nil {
		writeError(w, http.StatusServiceUnavailable, "engine is not running")
		return
	}

	resp, err := s.coreClient().QueryDNS(r.Context(), req.Domain, req.Type)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDNSFlush(w http.ResponseWriter, r *http.Request) {
	if s.coreClient() == nil {
		writeError(w, http.StatusServiceUnavailable, "engine is not running")
		return
	}

	if err := s.coreClient().FlushFakeIP(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "flushed": true})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	level := engine.LogLevel(r.URL.Query().Get("level"))
	limit := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	logs := s.engineMgr.RingLog().Snapshot(level, limit)
	// The delegated core logs into the machine session's ring; a local-only
	// snapshot would hide exactly the lines that explain a takeover failure.
	if s.runtime.Delegated() && s.delegate != nil {
		if remote, err := s.delegate.Logs(level, limit); err == nil {
			logs = mergeLogs(logs, remote, limit)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": logs})
}

// mergeLogs interleaves both rings newest-first and trims to the limit.
func mergeLogs(a, b []engine.LogEntry, limit int) []engine.LogEntry {
	merged := make([]engine.LogEntry, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) && len(merged) < limit {
		if a[i].Timestamp.After(b[j].Timestamp) {
			merged = append(merged, a[i])
			i++
		} else {
			merged = append(merged, b[j])
			j++
		}
	}
	for ; i < len(a) && len(merged) < limit; i++ {
		merged = append(merged, a[i])
	}
	for ; j < len(b) && len(merged) < limit; j++ {
		merged = append(merged, b[j])
	}
	return merged
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	prefs := s.runtime.Preferences()

	rep := diag.RunDoctor(r.Context(), s.coreClient(), s.coreStatus(), s.subMgr, prefs.TakeoverMode, prefs.RoutingMode, prefs.MixedPort)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleBugReport(w http.ResponseWriter, r *http.Request) {
	prefs := s.runtime.Preferences()

	rep := diag.GenerateBugReport(r.Context(), s.engineMgr, s.coreClient(), s.coreStatus(), s.subMgr, prefs.TakeoverMode, prefs.RoutingMode, prefs.MixedPort)
	writeJSON(w, http.StatusOK, rep)
}

// handleShutdown tears the runtime down before answering, so the caller
// learns "cleanup done" — engine down, proxy restored — not merely "exit
// accepted". service stop uses this because platform supervisors kill hard.
func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.cancelLifecycle()
	_, cleanupErr := s.runtime.Down()
	response := map[string]any{"ok": true, "shuttingDown": true, "cleanedUp": cleanupErr == nil}
	if cleanupErr != nil {
		response["error"] = cleanupErr.Error()
	}
	writeJSON(w, http.StatusOK, response)
	s.shutdownOnce.Do(func() { close(s.shutdownCh) })
}

// handleServiceInstall registers the machine-scoped tunnel host. The platform
// layer raises the native elevation prompt (UAC / osascript) itself, so this
// returns once the elevated helper is launched; callers confirm the outcome by
// polling capabilities.serviceInstalled.
func (s *Server) handleServiceInstall(w http.ResponseWriter, r *http.Request) {
	s.handleServiceChange(w, r, func(selfPath string) error {
		return service.Install(selfPath, service.ScopeSystem)
	}, "service installation requested")
}

// handleServiceUninstall is the symmetric removal, with the same elevation
// and confirmation contract.
func (s *Server) handleServiceUninstall(w http.ResponseWriter, r *http.Request) {
	s.handleServiceChange(w, r, func(string) error {
		return service.UninstallScope(service.ScopeSystem)
	}, "service removal requested")
}

func (s *Server) handleServiceChange(w http.ResponseWriter, r *http.Request, change func(selfPath string) error, message string) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error": "method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	selfPath, err := service.SelfPath()
	if err == nil {
		err = change(selfPath)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": message})
}

func (s *Server) handleWeb(w http.ResponseWriter, r *http.Request) {
	// API-miss contract: an unregistered /localapi path is a version skew or
	// a client bug — answer JSON 404 so the UI reports "not supported in
	// this build" instead of parsing the SPA fallback as a JSON response
	// (the HTML 200 crashed res.json() with a syntax error).
	if strings.HasPrefix(r.URL.Path, "/localapi/") {
		writeError(w, http.StatusNotFound, "unknown localapi endpoint")
		return
	}

	filePath := filepath.Join(s.webDir, filepath.Clean(r.URL.Path))
	// web 目錄歸界：本機任何進程都能連這個 loopback 端口，/../.. 之類的路徑
	// 不能逃出 web 目錄去讀 token、訂閱等 daemon 私有文件。
	if rel, relErr := filepath.Rel(s.webDir, filePath); relErr != nil ||
		rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		http.NotFound(w, r)
		return
	}
	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() || r.URL.Path == "/index.html" {
		indexPath := filepath.Join(s.webDir, "index.html")
		indexBytes, err := os.ReadFile(indexPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}

		metaTag := fmt.Sprintf(`<meta name="localapi-controller" content="%s">`, controllerProxyPath)
		if !s.secretRequired {
			metaTag += fmt.Sprintf("\n    "+`<meta name="localapi-token" content="%s">`, s.token)
		}
		html := strings.Replace(string(indexBytes), "<head>", "<head>\n    "+metaTag, 1)

		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
		return
	}

	http.ServeFile(w, r, filePath)
}

func (s *Server) runScheduledUpdates() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case now := <-ticker.C:
			if err := s.runtime.UpdateDue(s.lifecycle, now); err != nil && s.lifecycle.Err() == nil {
				s.engineMgr.RingLog().Append(engine.LogLevelError, "Scheduled subscription update or runtime application failed")
			}
			if s.account != nil {
				s.account.syncOverviewIfDue(now, 15*time.Minute)
			}
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

func decodeRuntimeRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := decoder.Decode(target); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "request body must contain one JSON value")
		return false
	}
	return true
}

func writeRuntimeError(w http.ResponseWriter, err error) {
	var inputError *runtimeInputError
	status := http.StatusInternalServerError
	if errors.As(err, &inputError) {
		status = http.StatusBadRequest
	}
	writeError(w, status, err.Error())
}

// handleSubSource reads (GET) the subscription's current source for the raw
// editor, or replaces it (PUT) via EditSource: the edited copy passes the
// detection, core and override gates, pins the subscription against
// automatic updates, and re-applies immediately when active.
func (s *Server) handleSubSource(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		id := r.URL.Query().Get("id")
		if id == "" {
			writeError(w, http.StatusBadRequest, "missing subscription id")
			return
		}
		if _, err := s.subMgr.Get(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		content, err := os.ReadFile(paths.SubSourcePath(id))
		if errors.Is(err, fs.ErrNotExist) {
			writeError(w, http.StatusNotFound, "no downloaded source; update the subscription first")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "content": string(content)})
	case http.MethodPut:
		var request struct {
			ID      string `json:"id"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid source edit request")
			return
		}
		if request.ID == "" {
			writeError(w, http.StatusBadRequest, "missing subscription id")
			return
		}
		meta, err := s.subMgr.EditSource(request.ID, []byte(request.Content))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if s.subMgr.ActiveID() == request.ID && s.engineMgr.IsRunning() {
			if err := s.runtime.Configure(r.Context(), runtimeOptions{}); err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "meta": meta})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleSubUnpin removes the pin an edited source carries, restoring the
// subscription to automatic updates.
func (s *Server) handleSubUnpin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var request struct {
		ID string `json:"id"`
	}
	if !decodeRuntimeRequest(w, r, &request) {
		return
	}
	if request.ID == "" {
		writeError(w, http.StatusBadRequest, "missing subscription id")
		return
	}
	meta, err := s.subMgr.SetSourcePinned(request.ID, false)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "meta": meta})
}
