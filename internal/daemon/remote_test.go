package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openxbond/xbond/internal/engine"
)

func remoteRecorder(handler http.HandlerFunc, method, path string, body []byte) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	handler(rec, req)
	return rec
}

func decodeRemoteReply(t *testing.T, rec *httptest.ResponseRecorder) remoteReply {
	t.Helper()
	var reply remoteReply
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatalf("decode remote reply: %v (%s)", err, rec.Body.String())
	}
	return reply
}

func TestRemoteApplyReturnsAcceptedThenSucceeds(t *testing.T) {
	t.Setenv("XBOND_DATA_DIR", t.TempDir())
	server := &Server{engineMgr: engine.NewManager(10)}
	started := make(chan struct{})
	release := make(chan struct{})
	server.remoteReload = func([]byte, map[string]string) error {
		close(started)
		<-release
		return nil
	}
	config := derivedTUNConfig(t, 19090)

	rec := remoteRecorder(server.handleRemoteApply, http.MethodPost, "/localapi/v0/remote/apply", config)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply returned %d: %s", rec.Code, rec.Body)
	}
	reply := decodeRemoteReply(t, rec)
	if !reply.Ok || !reply.Accepted || reply.ApplyState != delegatedApplyApplying {
		t.Fatalf("apply was not acknowledged asynchronously: %+v", reply)
	}
	if reply.Status.Running {
		t.Fatal("accepted reply claimed the core was already running")
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("background reload never started")
	}

	// Status must answer while the background reload is still running.
	statusRec := remoteRecorder(server.handleRemoteStatus, http.MethodGet, "/localapi/v0/remote/status", nil)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status returned %d: %s", statusRec.Code, statusRec.Body)
	}
	status := decodeRemoteReply(t, statusRec)
	if status.ApplyState != delegatedApplyApplying || status.ApplyError != "" {
		t.Fatalf("unexpected in-flight apply state: %+v", status)
	}

	close(release)
	waitFor(t, func() bool {
		rec := remoteRecorder(server.handleRemoteStatus, http.MethodGet, "/localapi/v0/remote/status", nil)
		reply := decodeRemoteReply(t, rec)
		return reply.ApplyState == delegatedApplySucceeded
	})
	final := decodeRemoteReply(t, remoteRecorder(server.handleRemoteStatus, http.MethodGet, "/localapi/v0/remote/status", nil))
	if final.ApplyError != "" {
		t.Fatalf("successful apply retained an error: %+v", final)
	}
}

func TestRemoteApplyBackgroundFailurePublishesError(t *testing.T) {
	t.Setenv("XBOND_DATA_DIR", t.TempDir())
	server := &Server{engineMgr: engine.NewManager(10)}
	const reloadErr = "injected reload failure: cache-file boom"
	server.remoteReload = func([]byte, map[string]string) error {
		return errors.New(reloadErr)
	}
	config := derivedTUNConfig(t, 19090)

	rec := remoteRecorder(server.handleRemoteApply, http.MethodPost, "/localapi/v0/remote/apply", config)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply returned %d: %s", rec.Code, rec.Body)
	}
	accepted := decodeRemoteReply(t, rec)
	if !accepted.Accepted {
		t.Fatalf("apply was not accepted: %+v", accepted)
	}
	waitFor(t, func() bool {
		reply := decodeRemoteReply(t, remoteRecorder(server.handleRemoteStatus, http.MethodGet, "/localapi/v0/remote/status", nil))
		return reply.ApplyState == delegatedApplyFailed
	})
	failed := decodeRemoteReply(t, remoteRecorder(server.handleRemoteStatus, http.MethodGet, "/localapi/v0/remote/status", nil))
	if !strings.Contains(failed.ApplyError, reloadErr) {
		t.Fatalf("applyError lost the reload failure text: %q", failed.ApplyError)
	}
	if failed.Status.Running {
		t.Fatal("failed apply reported a running core")
	}
}

func TestRemoteStopCancelsQueuedApply(t *testing.T) {
	t.Setenv("XBOND_DATA_DIR", t.TempDir())
	server := &Server{engineMgr: engine.NewManager(10)}
	var reloads atomic.Int32
	firstStarted := make(chan struct{})
	firstRelease := make(chan struct{})
	server.remoteReload = func([]byte, map[string]string) error {
		if reloads.Add(1) == 1 {
			close(firstStarted)
			<-firstRelease
		}
		return nil
	}
	config := derivedTUNConfig(t, 19090)

	if rec := remoteRecorder(server.handleRemoteApply, http.MethodPost, "/localapi/v0/remote/apply", config); rec.Code != http.StatusOK {
		t.Fatalf("first apply returned %d: %s", rec.Code, rec.Body)
	}
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first background reload never started")
	}
	if rec := remoteRecorder(server.handleRemoteApply, http.MethodPost, "/localapi/v0/remote/apply", config); rec.Code != http.StatusOK {
		t.Fatalf("queued apply returned %d: %s", rec.Code, rec.Body)
	}

	stopDone := make(chan int, 1)
	go func() {
		stopDone <- remoteRecorder(server.handleRemoteStop, http.MethodPost, "/localapi/v0/remote/stop", []byte("{}")).Code
	}()
	// Let Stop increment the generation and wait behind the first reload.
	waitFor(t, func() bool {
		server.applyMu.Lock()
		defer server.applyMu.Unlock()
		return server.applyGen == 3 && server.applyPending == nil
	})
	close(firstRelease)
	if code := <-stopDone; code != http.StatusOK {
		t.Fatalf("stop returned %d", code)
	}
	if got := reloads.Load(); got != 1 {
		t.Fatalf("queued apply ran despite stop: reloads=%d", got)
	}
	state, applyErr := server.delegatedApplySnapshot()
	if state != delegatedApplyIdle || applyErr != "" {
		t.Fatalf("stop did not leave apply idle: state=%q err=%q", state, applyErr)
	}
}
