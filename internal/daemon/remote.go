package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/openxbond/xbond/internal/engine"
	"github.com/openxbond/xbond/internal/platform/wintun"
)

// Delegation endpoints for the machine-scoped daemon. They are registered
// only on the privileged transport's mux (named pipe / unix socket), never
// on the token-authenticated TCP listener — admission happens at connect
// time via caller identity, so a request here is already authenticated.
// maxDelegatedConfigBytes bounds a runtime config push; real derivations
// land far below this and anything larger is malformed.
const maxDelegatedConfigBytes = 8 << 20

// delegatedSelectionsHeader carries the delegator's saved node selections
// alongside the pushed runtime config, so the machine session's fresh core
// starts with the user's picks instead of group defaults. JSON object of
// group name → node name.
const delegatedSelectionsHeader = "X-XBond-Delegated-Selections"

func (s *Server) registerRemoteRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/localapi/v0/remote/apply", s.handleRemoteApply)
	mux.HandleFunc("/localapi/v0/remote/stop", s.handleRemoteStop)
	mux.HandleFunc("/localapi/v0/remote/status", s.handleRemoteStatus)
	mux.HandleFunc("/localapi/v0/remote/logs", s.handleRemoteLogs)
	mux.HandleFunc("/localapi/v0/remote/rules", s.handleRemoteRules)
}

const (
	delegatedApplyIdle      = "idle"
	delegatedApplyApplying  = "applying"
	delegatedApplySucceeded = "succeeded"
	delegatedApplyFailed    = "failed"
)

// delegatedApplyRequest is one accepted apply waiting for or running in the
// single background apply worker.
type delegatedApplyRequest struct {
	config     []byte
	selections map[string]string
	gen        uint64
}

// handleRemoteApply accepts a delegated runtime config: it validates the
// request and wintun extraction synchronously, then runs the core Reload in
// the background so a cold start cannot time out the delegation transport.
// Progress and failure are published through remote/status.
func (s *Server) handleRemoteApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, remoteReply{Error: "method not allowed"})
		return
	}
	config, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDelegatedConfigBytes))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, remoteReply{Error: fmt.Sprintf("read runtime config: %v", err)})
		return
	}
	meta, err := engine.InspectConfig(config)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, remoteReply{Error: fmt.Sprintf("inspect runtime config: %v", err)})
		return
	}
	if meta.TakeoverMode != engine.ModeTun {
		writeJSON(w, http.StatusBadRequest, remoteReply{Error: fmt.Sprintf("refusing to run a %s takeover in the machine session; only TUN is delegated", meta.TakeoverMode)})
		return
	}
	// A malformed selections header is a broken peer, not a degraded apply:
	// silently dropping the user's picks would hide the exact defect this
	// header exists to fix.
	selections, err := delegatedSelectionsFromHeader(r.Header.Get(delegatedSelectionsHeader))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, remoteReply{Error: err.Error()})
		return
	}
	if !wintun.EnsureLocal() {
		writeJSON(w, http.StatusInternalServerError, remoteReply{Error: "wintun.dll could not be extracted for the system service"})
		return
	}

	req := &delegatedApplyRequest{config: config, selections: selections}
	s.applyMu.Lock()
	s.applyGen++
	req.gen = s.applyGen
	s.applyState = delegatedApplyApplying
	s.applyError = ""
	queued := s.applyWorker
	if queued {
		// Only the latest pending config matters; overwrite any older one.
		s.applyPending = req
	} else {
		s.applyWorker = true
	}
	s.applyMu.Unlock()

	if !queued {
		go s.runDelegatedApply(req)
	}
	writeJSON(w, http.StatusOK, remoteReply{
		Ok:         true,
		Accepted:   true,
		ApplyState: delegatedApplyApplying,
		Status:     s.engineMgr.Status(),
	})
}

// runDelegatedApply executes accepted applies one at a time. A newer apply
// replaces the pending slot while a Reload is running; Stop increments the
// generation and clears the pending slot so queued work cannot revive a
// stopped service.
func (s *Server) runDelegatedApply(req *delegatedApplyRequest) {
	for req != nil {
		s.applyExecMu.Lock()
		s.applyMu.Lock()
		valid := req.gen == s.applyGen
		s.applyMu.Unlock()
		var reloadErr error
		if valid {
			reloadErr = s.reloadRemote(req.config, req.selections)
		}
		s.applyExecMu.Unlock()

		s.applyMu.Lock()
		if valid && req.gen == s.applyGen {
			if reloadErr != nil {
				s.applyState = delegatedApplyFailed
				s.applyError = reloadErr.Error()
			} else {
				s.applyState = delegatedApplySucceeded
				s.applyError = ""
			}
		}
		next := s.applyPending
		s.applyPending = nil
		if next != nil && next.gen != s.applyGen {
			next = nil
		}
		if next == nil {
			s.applyWorker = false
			s.applyMu.Unlock()
			return
		}
		req = next
		s.applyMu.Unlock()
	}
}

func (s *Server) reloadRemote(config []byte, selections map[string]string) error {
	if s.remoteReload != nil {
		return s.remoteReload(config, selections)
	}
	return s.engineMgr.Reload(config, selections)
}

func (s *Server) handleRemoteStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, remoteReply{Error: "method not allowed"})
		return
	}
	s.applyMu.Lock()
	s.applyGen++
	stopGen := s.applyGen
	s.applyPending = nil
	s.applyMu.Unlock()

	// Serialize with the background worker's Reload so a stop cannot
	// interleave and leave a queued apply starting after the stop.
	s.applyExecMu.Lock()
	err := s.engineMgr.Stop()
	s.applyExecMu.Unlock()

	s.applyMu.Lock()
	if err != nil {
		if s.applyGen == stopGen {
			s.applyState = delegatedApplyFailed
			s.applyError = err.Error()
		}
		s.applyMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, remoteReply{Error: err.Error()})
		return
	}
	if s.applyGen == stopGen {
		s.applyState = delegatedApplyIdle
		s.applyError = ""
	}
	s.applyMu.Unlock()
	writeJSON(w, http.StatusOK, remoteReply{Ok: true})
}

func (s *Server) delegatedApplySnapshot() (string, string) {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	state := s.applyState
	if state == "" {
		state = delegatedApplyIdle
	}
	return state, s.applyError
}

func (s *Server) handleRemoteStatus(w http.ResponseWriter, r *http.Request) {
	state, applyErr := s.delegatedApplySnapshot()
	writeJSON(w, http.StatusOK, remoteReply{
		Ok:            true,
		Status:        s.engineMgr.Status(),
		WintunMissing: !wintun.PresentLocal(),
		ApplyState:    state,
		ApplyError:    applyErr,
	})
}

func (s *Server) handleRemoteLogs(w http.ResponseWriter, r *http.Request) {
	level := engine.LogLevel(r.URL.Query().Get("level"))
	limit := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	logs := s.engineMgr.RingLog().Snapshot(level, limit)
	writeJSON(w, http.StatusOK, map[string]any{"logs": logs})
}

// delegatedSelectionsFromHeader parses the delegator's saved selections
// header: empty means "no saved picks", malformed JSON is an error so a
// broken peer cannot silently drop the user's node selections.
func delegatedSelectionsFromHeader(raw string) (map[string]string, error) {
	if raw == "" {
		return nil, nil
	}
	var selections map[string]string
	if err := json.Unmarshal([]byte(raw), &selections); err != nil {
		return nil, fmt.Errorf("malformed %s: %w", delegatedSelectionsHeader, err)
	}
	return selections, nil
}

// handleRemoteRules serves the machine session's core rules over the
// privileged transport, so the user session's rules page works while the
// delegated TUN core runs there (same shape as remote/logs).
func (s *Server) handleRemoteRules(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, remoteReply{Error: "method not allowed"})
		return
	}
	query, err := ruleQueryFromRequest(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, remoteReply{Error: err.Error()})
		return
	}
	page, ok := s.engineMgr.RulesPage(query)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, remoteReply{Error: "engine is not running"})
		return
	}
	writeJSON(w, http.StatusOK, page)
}
