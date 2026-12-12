package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

type hostingRequestForm struct {
	Purpose string `json:"purpose"`
	Region  string `json:"region"`
}

func (s *Service) handleCreateHostingRequest(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	tenantID, ok := hostingTenantID(w, r)
	if !ok {
		return
	}
	if _, err := s.tenants.Authorize(r.Context(), user, tenantID, tenant.Admin); err != nil {
		s.writeTenantAuthorization(w, r, err)
		return
	}
	var form hostingRequestForm
	if err := decodeStrict(r, &form); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	request, err := s.store.CreateHostingRequest(r.Context(), tenantID, user.ID, form.Purpose, form.Region)
	if errors.Is(err, store.ErrConflict) {
		writeError(w, http.StatusConflict, "a pending hosting request already exists")
		return
	}
	if errors.Is(err, store.ErrInvalid) {
		writeError(w, http.StatusBadRequest, "invalid purpose or region")
		return
	}
	if err != nil {
		s.log.Warn("create hosting request", "tenant", tenantID, "user", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusCreated, request)
}

func (s *Service) handleTenantHostingRequests(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	tenantID, ok := hostingTenantID(w, r)
	if !ok {
		return
	}
	if _, err := s.tenants.Authorize(r.Context(), user, tenantID, tenant.Member); err != nil {
		s.writeTenantAuthorization(w, r, err)
		return
	}
	requests, err := s.store.ListTenantHostingRequests(r.Context(), tenantID)
	if err != nil {
		s.log.Warn("list tenant hosting requests", "tenant", tenantID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, requests)
}

// hostingTenantID parses the {id} path value, answering 404 for anything
// that is not a positive integer.
func hostingTenantID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return 0, false
	}
	return id, true
}

func (s *Service) writeTenantAuthorization(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, tenant.ErrForbidden) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	s.log.Warn("authorize tenant", "error", err)
	writeError(w, http.StatusInternalServerError, "internal server error")
}

func decodeStrict(r *http.Request, dst any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("request body must contain one JSON object")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// IsPlatformAdmin reports whether user is a platform administrator: either a
// grant in the platform_admins table, made by redeeming the bootstrap token or
// by `appd admin grant`, or an identity named in the deprecated
// Config.PlatformAdmins file. A token claim or a request cannot grant it, and
// with no grants and no configured admins nobody is one.
//
// A database failure is logged and treated as "not an admin": the file is the
// only other source, and refusing is the safe answer.
func (s *Service) IsPlatformAdmin(ctx context.Context, user store.User) bool {
	if _, ok := s.cfg.PlatformAdmins[user.Issuer+"|"+user.Subject]; ok {
		return true
	}
	if user.ID <= 0 {
		return false
	}
	granted, err := s.store.PlatformAdminExists(ctx, user.ID)
	if err != nil {
		s.log.Warn("check platform admin", "user", user.ID, "error", err)
		return false
	}
	return granted
}

// AnyPlatformAdmin reports whether anyone is a platform admin yet, from either
// source. The bootstrap token is minted only while this is false, and the
// bootstrap page answers 404 once it is true.
func (s *Service) AnyPlatformAdmin(ctx context.Context) (bool, error) {
	if len(s.cfg.PlatformAdmins) > 0 {
		return true, nil
	}
	n, err := s.store.CountPlatformAdmins(ctx)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *Service) handleAdminHostingRequests(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	if !s.IsPlatformAdmin(r.Context(), user) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	state := r.URL.Query().Get("state")
	if state == "" {
		state = store.StatePending
	}
	if !store.ValidHostingState(state) {
		writeError(w, http.StatusBadRequest, "invalid state")
		return
	}
	requests, err := s.store.ListHostingRequests(r.Context(), state)
	if err != nil {
		s.log.Warn("list admin hosting requests", "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, requests)
}

func (s *Service) handleApproveHostingRequest(w http.ResponseWriter, r *http.Request) {
	s.handleDecision(w, r, store.StateApproved)
}

func (s *Service) handleDenyHostingRequest(w http.ResponseWriter, r *http.Request) {
	s.handleDecision(w, r, store.StateDenied)
}

func (s *Service) handleDecision(w http.ResponseWriter, r *http.Request, state string) {
	user, _ := UserFrom(r.Context())
	if !s.IsPlatformAdmin(r.Context(), user) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	id, ok := hostingTenantID(w, r)
	if !ok {
		return
	}
	request, err := s.DecideHostingRequest(r.Context(), user, id, state)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, "hosting request is no longer pending")
	case err != nil:
		s.log.Warn("decide hosting request", "id", id, "state", state, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
	default:
		writeJSON(w, http.StatusOK, request)
	}
}

// ErrNotPlatformAdmin reports a platform-admin action attempted by someone who
// is not one of the configured platform administrators.
var ErrNotPlatformAdmin = errors.New("auth: platform admin required")

// DecideHostingRequest decides a pending hosting request as user: it refuses a
// caller who is not a platform admin, commits the decision, and then, for an
// approval, emits the approval event. The API and the portal both call this
// one implementation.
//
// It returns ErrNotPlatformAdmin, store.ErrNotFound for an unknown id,
// store.ErrConflict when the request is no longer pending, or another store
// error. A failing event consumer is logged and leaves the committed decision
// in place.
func (s *Service) DecideHostingRequest(ctx context.Context, user store.User, id int64, state string) (store.HostingRequest, error) {
	if !s.IsPlatformAdmin(ctx, user) {
		return store.HostingRequest{}, ErrNotPlatformAdmin
	}
	request, err := s.store.DecideHostingRequest(ctx, id, user.ID, state, s.now())
	if err != nil {
		return store.HostingRequest{}, err
	}
	if state == store.StateApproved {
		s.emitApproved(ctx, request)
	}
	return request, nil
}

// approvalEventTimeout bounds how long an approval waits on the provisioner.
const approvalEventTimeout = 10 * time.Second

// emitApproved tells the provisioner about a decision that is already
// committed. A failure is logged and never undoes the approval: the human
// decision stands, and the provisioner can reconcile from approved requests.
func (s *Service) emitApproved(ctx context.Context, request store.HostingRequest) {
	if s.cfg.Events == nil {
		return
	}
	// Detach from the request: the decision is committed, so a client that
	// disconnects now must not cancel the event. Keep a bound on it instead.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), approvalEventTimeout)
	defer cancel()
	if err := s.cfg.Events.HostingApproved(ctx, request); err != nil {
		s.log.Warn("hosting approval event failed", "id", request.ID, "error", err)
	}
}
