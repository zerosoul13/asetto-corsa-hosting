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

// Errors LookupPair and ClaimPair return besides agents.ErrInvalidCode,
// agents.ErrPairDelivery, store.ErrNotFound and tenant.ErrForbidden.
var (
	// ErrPairingOff means appd runs without a pairing channel.
	ErrPairingOff = errors.New("pairing is not enabled")
	// ErrPairRateLimited means the user used up their attempts for the minute.
	ErrPairRateLimited = errors.New("too many pairing attempts")
	// ErrInvalidServerName means the name is not 1 to 64 characters.
	ErrInvalidServerName = errors.New("name must contain 1 to 64 characters")
)

// LookupPair reports what the server waiting behind code said about itself,
// without spending the code. It is the one place the lookup is authorized and
// rate limited, for the API and the portal alike: the user must be the tenant's
// owner or a platform admin, and has a budget of attempts per minute.
func (s *Service) LookupPair(ctx context.Context, user store.User, tenantID int64, code string) (agents.PendingPair, error) {
	if err := s.guardPairing(ctx, user, tenantID); err != nil {
		return agents.PendingPair{}, err
	}
	info, found := s.cfg.Pairing.LookupPair(code)
	if !found {
		return agents.PendingPair{}, agents.ErrInvalidCode
	}
	return info, nil
}

// ClaimPair binds the server waiting behind code to tenantID under name and
// returns the new agent id, under the same authorization and rate limit as
// LookupPair. name is trimmed and must be 1 to 64 characters.
func (s *Service) ClaimPair(ctx context.Context, user store.User, tenantID int64, code, name string) (string, error) {
	if err := s.guardPairing(ctx, user, tenantID); err != nil {
		return "", err
	}
	name, valid := validServerName(name)
	if !valid {
		return "", ErrInvalidServerName
	}
	id, err := s.cfg.Pairing.ClaimPair(ctx, code, tenantID, name)
	if err == nil {
		s.log.Info("server paired", "agent", id, "tenant", tenantID)
	}
	return id, err
}

// guardPairing runs what both calls need, in order: pairing exists, the caller
// is within their attempt budget, and the caller may act on the tenant.
func (s *Service) guardPairing(ctx context.Context, user store.User, tenantID int64) error {
	if s.cfg.Pairing == nil {
		return ErrPairingOff
	}
	if !s.pairLimiter.allow("user:"+strconv.FormatInt(user.ID, 10), s.now()) {
		return ErrPairRateLimited
	}
	return s.authorizeClaim(ctx, user, tenantID)
}

// authorizeClaim lets a platform admin act on any existing tenant and anyone
// else only as the tenant's owner. A stranger gets store.ErrNotFound and a
// member without the role tenant.ErrForbidden, like every other tenant route.
func (s *Service) authorizeClaim(ctx context.Context, user store.User, tenantID int64) error {
	if s.IsPlatformAdmin(ctx, user) {
		exists, err := s.store.TenantExists(ctx, tenantID)
		if err != nil {
			return err
		}
		if !exists {
			return store.ErrNotFound
		}
		return nil
	}
	_, err := s.tenants.Authorize(ctx, user, tenantID, tenant.Owner)
	return err
}

// handleLookupPair shows the confirm screen's facts for a code.
func (s *Service) handleLookupPair(w http.ResponseWriter, r *http.Request) {
	tenantID, form, user, ok := s.pairingRequest(w, r)
	if !ok {
		return
	}
	info, err := s.LookupPair(r.Context(), user, tenantID, form.Code)
	if err != nil {
		s.writePairError(w, r, tenantID, err)
		return
	}
	writeJSON(w, http.StatusOK, pendingServer{
		Hostname: info.Hostname, SourceIP: info.SourceIP, DialledAt: info.DialledAt.UTC().Format(time.RFC3339),
	})
}

// handleClaimPair binds a waiting server to the tenant: a tenant's owner may
// claim into it, and a platform admin into any tenant.
func (s *Service) handleClaimPair(w http.ResponseWriter, r *http.Request) {
	tenantID, form, user, ok := s.pairingRequest(w, r)
	if !ok {
		return
	}
	id, err := s.ClaimPair(r.Context(), user, tenantID, form.Code, form.Name)
	if err != nil {
		s.writePairError(w, r, tenantID, err)
		return
	}
	name, _ := validServerName(form.Name)
	writeJSON(w, http.StatusCreated, claimedServer{ID: id, Name: name})
}

// pairingRequest reads the tenant id and the JSON body, answering 404 and 400
// itself; a bad body is refused only after the caller passes the guard. Authorization and the attempt budget are LookupPair's and
// ClaimPair's, so the portal cannot get around them.
func (s *Service) pairingRequest(w http.ResponseWriter, r *http.Request) (int64, claimForm, store.User, bool) {
	var form claimForm
	tenantID, ok := hostingTenantID(w, r)
	if !ok {
		return 0, form, store.User{}, false
	}
	user, _ := UserFrom(r.Context())
	if err := decodeStrict(r, &form); err != nil {
		// Refuse a stranger with 404 before admitting the body was bad, so a
		// malformed request does not reveal that the tenant exists.
		if gerr := s.guardPairing(r.Context(), user, tenantID); gerr != nil {
			s.writePairError(w, r, tenantID, gerr)
			return 0, form, store.User{}, false
		}
		writeError(w, http.StatusBadRequest, "invalid request")
		return 0, form, store.User{}, false
	}
	return tenantID, form, user, true
}

// writePairError answers what LookupPair or ClaimPair refused.
func (s *Service) writePairError(w http.ResponseWriter, r *http.Request, tenantID int64, err error) {
	switch {
	case errors.Is(err, ErrPairingOff):
		http.NotFound(w, r)
	case errors.Is(err, ErrPairRateLimited):
		w.Header().Set("Retry-After", strconv.Itoa(int(loginWindow/time.Second)))
		writeError(w, http.StatusTooManyRequests, "too many attempts; wait a minute")
	case errors.Is(err, ErrInvalidServerName):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, agents.ErrInvalidCode):
		writeError(w, http.StatusNotFound, invalidCodeMessage)
	case errors.Is(err, agents.ErrPairDelivery):
		writeError(w, http.StatusBadGateway, "the server did not receive its credential; ask it for a new code")
	default:
		s.writeTenantAuthorization(w, r, err)
	}
}
