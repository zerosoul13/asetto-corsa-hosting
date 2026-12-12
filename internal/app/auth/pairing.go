package auth

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

// PairingChannel is the servers waiting to be claimed. It is deliberately
// narrow so a test can fake it; *agents.Service implements it. There is no
// way to list waiting servers: a code has to be typed to be found.
type PairingChannel interface {
	// LookupPair reports what a waiting server said about itself, without
	// spending its code.
	LookupPair(code string) (agents.PendingPair, bool)
	// ClaimPair spends the code, mints a credential bound to tenantID and
	// delivers it to the waiting server. It returns the new agent id.
	ClaimPair(ctx context.Context, code string, tenantID int64, name string) (string, error)
}

// claimForm is the JSON body of the lookup and claim calls; lookup ignores
// Name.
type claimForm struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// pendingServer is the response of a lookup: what to show the person
// confirming. Hostname is the server's own word and may be anything.
type pendingServer struct {
	Hostname  string `json:"hostname"`
	SourceIP  string `json:"source_ip"`
	DialledAt string `json:"dialled_at"`
}

// claimedServer is the response of a claim. The credential is not in it: it
// went to the server over the connection that is waiting for it.
type claimedServer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

const invalidCodeMessage = "invalid or expired code"

// handleLookupPair shows the confirm screen's facts for a code.
func (s *Service) handleLookupPair(w http.ResponseWriter, r *http.Request) {
	_, form, ok := s.pairingRequest(w, r, false)
	if !ok {
		return
	}
	info, found := s.cfg.Pairing.LookupPair(form.Code)
	if !found {
		writeError(w, http.StatusNotFound, invalidCodeMessage)
		return
	}
	writeJSON(w, http.StatusOK, pendingServer{
		Hostname: info.Hostname, SourceIP: info.SourceIP, DialledAt: info.DialledAt.UTC().Format(time.RFC3339),
	})
}

// handleClaimPair binds a waiting server to the tenant: a tenant's owner may
// claim into it, and a platform admin into any tenant.
func (s *Service) handleClaimPair(w http.ResponseWriter, r *http.Request) {
	tenantID, form, ok := s.pairingRequest(w, r, true)
	if !ok {
		return
	}
	name, _ := validServerName(form.Name)
	id, err := s.cfg.Pairing.ClaimPair(r.Context(), form.Code, tenantID, name)
	switch {
	case errors.Is(err, agents.ErrInvalidCode):
		writeError(w, http.StatusNotFound, invalidCodeMessage)
	case errors.Is(err, agents.ErrPairDelivery):
		writeError(w, http.StatusBadGateway, "the server did not receive its credential; ask it for a new code")
	case err != nil:
		s.log.Warn("claim pairing code", "tenant", tenantID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
	default:
		s.log.Info("server paired", "agent", id, "tenant", tenantID)
		writeJSON(w, http.StatusCreated, claimedServer{ID: id, Name: name})
	}
}

// pairingRequest runs everything the two calls share, in order: the route
// exists, the caller is within their attempt budget, the caller may act on the
// tenant, and the body is well formed (with a valid name when naming is set).
// It answers the failure itself.
func (s *Service) pairingRequest(w http.ResponseWriter, r *http.Request, naming bool) (int64, claimForm, bool) {
	var form claimForm
	tenantID, ok := hostingTenantID(w, r)
	if !ok {
		return 0, form, false
	}
	user, _ := UserFrom(r.Context())
	if s.cfg.Pairing == nil {
		http.NotFound(w, r)
		return 0, form, false
	}
	if !s.pairLimiter.allow("user:"+strconv.FormatInt(user.ID, 10), s.now()) {
		w.Header().Set("Retry-After", strconv.Itoa(int(loginWindow/time.Second)))
		writeError(w, http.StatusTooManyRequests, "too many attempts; wait a minute")
		return 0, form, false
	}
	if !s.mayClaim(w, r, user, tenantID) {
		return 0, form, false
	}
	if err := decodeStrict(r, &form); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return 0, form, false
	}
	if _, valid := validServerName(form.Name); naming && !valid {
		writeError(w, http.StatusBadRequest, "name must contain 1 to 64 characters")
		return 0, form, false
	}
	return tenantID, form, true
}

// mayClaim lets a platform admin act on any existing tenant and anyone else
// only as the tenant's owner. A stranger gets 404 and a member without the
// role 403, like every other tenant route; it answers the refusal itself.
func (s *Service) mayClaim(w http.ResponseWriter, r *http.Request, user store.User, tenantID int64) bool {
	if s.IsPlatformAdmin(r.Context(), user) {
		return s.tenantExists(w, r, tenantID)
	}
	if _, err := s.tenants.Authorize(r.Context(), user, tenantID, tenant.Owner); err != nil {
		s.writeTenantAuthorization(w, r, err)
		return false
	}
	return true
}
