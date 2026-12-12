package auth

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

// maxServerNameRunes bounds the name an admin gives an enrolled server.
const maxServerNameRunes = 64

// enrollServerForm is the JSON body of POST /api/admin/tenants/{id}/servers.
type enrollServerForm struct {
	Name string `json:"name"`
}

// enrolledServer is the response of POST /api/admin/tenants/{id}/servers. The
// credential is the one and only copy of the secret; it is never logged or
// stored in the clear.
type enrolledServer struct {
	ID         string `json:"id"`
	Credential string `json:"credential"`
	Install    string `json:"install"`
}

// tenantServer is one server in the tenant's list.
type tenantServer struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Connected bool          `json:"connected"`
	State     string        `json:"state"`
	LastSeen  *string       `json:"last_seen,omitempty"`
	Checks    []serverCheck `json:"checks"`
}

// serverCheck is one staged enrollment check: pass, fail or retry with a
// reason.
type serverCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// handleEnrollServer mints a credential bound to the tenant. Only platform
// admins may call it; the tenant must already exist.
func (s *Service) handleEnrollServer(w http.ResponseWriter, r *http.Request) {
	if user, _ := UserFrom(r.Context()); !s.IsPlatformAdmin(r.Context(), user) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	tenantID, ok := hostingTenantID(w, r)
	if !ok {
		return
	}
	if !s.tenantExists(w, r, tenantID) {
		return
	}
	var form enrollServerForm
	if err := decodeStrict(r, &form); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	name, ok := validServerName(form.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "name must contain 1 to 64 characters")
		return
	}
	id, credential, err := agents.MintForTenant(r.Context(), s.store, tenantID, name, s.now())
	if err != nil {
		s.log.Warn("enroll server", "tenant", tenantID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	// The credential is deliberately absent here: it is shown once, in the
	// response body, and must never reach the logs.
	s.log.Info("agent credential minted for tenant", "agent", id, "tenant", tenantID)
	writeJSON(w, http.StatusCreated, enrolledServer{
		ID: id, Credential: credential, Install: s.installCommand(),
	})
}

// tenantExists answers 404 when the tenant is unknown and reports whether the
// caller may continue.
func (s *Service) tenantExists(w http.ResponseWriter, r *http.Request, tenantID int64) bool {
	exists, err := s.store.TenantExists(r.Context(), tenantID)
	switch {
	case err != nil:
		s.log.Warn("check tenant for enrollment", "tenant", tenantID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return false
	case !exists:
		http.NotFound(w, r)
		return false
	}
	return true
}

// validServerName trims name and reports whether it is 1 to 64 characters.
func validServerName(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	if n := len([]rune(name)); n == 0 || n > maxServerNameRunes {
		return "", false
	}
	return name, true
}

// installCommand is the suggested installer invocation. The public URL is
// filled in; the credential path is a placeholder the operator replaces with
// the file they wrote the credential to.
func (s *Service) installCommand() string {
	return "sudo deploy/linux/install.sh --agent-url " + s.cfg.PublicURL + " --agent-credential-file <path>"
}

// handleRevokeServer revokes an enrolled server's credential. Only platform
// admins may call it.
func (s *Service) handleRevokeServer(w http.ResponseWriter, r *http.Request) {
	if user, _ := UserFrom(r.Context()); !s.IsPlatformAdmin(r.Context(), user) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	id := r.PathValue("agentID")
	if id == "" {
		http.NotFound(w, r)
		return
	}
	err := s.store.RevokeAgent(r.Context(), id, s.now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	case err != nil:
		s.log.Warn("revoke server", "agent", id, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
	default:
		s.log.Info("agent credential revoked by admin", "agent", id)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleTenantServers lists a tenant's enrolled servers with their live state
// and staged enrollment checks. Any member may read it; anyone else gets 404.
func (s *Service) handleTenantServers(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	tenantID, ok := hostingTenantID(w, r)
	if !ok {
		return
	}
	if _, err := s.tenants.Authorize(r.Context(), user, tenantID, tenant.Member); err != nil {
		s.writeTenantAuthorization(w, r, err)
		return
	}
	rows, err := s.store.AgentsForTenant(r.Context(), tenantID)
	if err != nil {
		s.log.Warn("list tenant servers", "tenant", tenantID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	out := make([]tenantServer, 0, len(rows))
	for _, row := range rows {
		out = append(out, s.serverView(row))
	}
	writeJSON(w, http.StatusOK, out)
}

// serverView combines a stored agent with the live channel state. With no
// channel wired, every server reads as disconnected and Unknown.
func (s *Service) serverView(a store.Agent) tenantServer {
	view := agents.View{State: agents.Unknown}
	connected := false
	if s.cfg.Servers != nil {
		view = s.cfg.Servers.View(a.ID)
		connected = s.cfg.Servers.Connected(a.ID)
	}
	if view.State == "" {
		view.State = agents.Unknown
	}
	srv := tenantServer{
		ID: a.ID, Name: a.Name, Connected: connected, State: view.State,
		Checks: []serverCheck{connectedCheck(connected), readyCheck(view.State), reachableCheck()},
	}
	if !view.LastSeen.IsZero() {
		seen := view.LastSeen.UTC().Format(time.RFC3339)
		srv.LastSeen = &seen
	}
	return srv
}

// Staged enrollment check statuses.
const (
	checkPass  = "pass"
	checkFail  = "fail"
	checkRetry = "retry"
)

func connectedCheck(connected bool) serverCheck {
	if connected {
		return serverCheck{Name: "connected", Status: checkPass, Reason: "the server is connected"}
	}
	return serverCheck{Name: "connected", Status: checkFail, Reason: "the server has not connected yet"}
}

func readyCheck(state string) serverCheck {
	switch state {
	case "Running":
		return serverCheck{Name: "ready", Status: checkPass, Reason: "the server is running"}
	case agents.Unknown:
		return serverCheck{Name: "ready", Status: checkRetry, Reason: "not reported over the channel yet"}
	default:
		return serverCheck{Name: "ready", Status: checkRetry, Reason: "server is " + state}
	}
}

func reachableCheck() serverCheck {
	return serverCheck{Name: "reachable", Status: checkRetry, Reason: "not reported over the channel yet"}
}
