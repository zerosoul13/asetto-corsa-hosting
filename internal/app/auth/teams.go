package auth

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

type teamNameForm struct {
	Name string `json:"name"`
}

type inviteAcceptForm struct {
	Token string `json:"token"`
}

type memberRoleForm struct {
	Role string `json:"role"`
}

type transferForm struct {
	UserID int64 `json:"user_id"`
}

func (s *Service) handleCreateTeam(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	var form teamNameForm
	if err := decodeStrict(r, &form); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	team, err := s.tenants.CreateTeam(r.Context(), user, form.Name)
	if err != nil {
		s.writeTeamError(w, r, "create team", err)
		return
	}
	writeJSON(w, http.StatusCreated, team)
}

func (s *Service) handleRenameTeam(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	id, ok := hostingTenantID(w, r)
	if !ok {
		return
	}
	var form teamNameForm
	if err := decodeStrict(r, &form); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	team, err := s.tenants.RenameTeam(r.Context(), user, id, form.Name)
	if err != nil {
		s.writeTeamError(w, r, "rename team", err)
		return
	}
	writeJSON(w, http.StatusOK, team)
}

func (s *Service) handleDeleteTeam(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	id, ok := hostingTenantID(w, r)
	if !ok {
		return
	}
	if err := s.tenants.DeleteTeam(r.Context(), user, id); err != nil {
		s.writeTeamError(w, r, "delete team", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleCreateInvite returns the invite token exactly once; nothing about it is
// logged.
func (s *Service) handleCreateInvite(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	id, ok := hostingTenantID(w, r)
	if !ok {
		return
	}
	invite, err := s.tenants.Invite(r.Context(), user, id)
	if err != nil {
		s.writeTeamError(w, r, "create team invite", err)
		return
	}
	writeJSON(w, http.StatusCreated, invite)
}

func (s *Service) handleAcceptInvite(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	var form inviteAcceptForm
	if err := decodeStrict(r, &form); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	tenantID, err := s.tenants.Accept(r.Context(), user, form.Token)
	if err != nil {
		s.writeTeamError(w, r, "accept team invite", err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		TenantID int64 `json:"tenant_id"`
	}{tenantID})
}

func (s *Service) handleTeamMembers(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	id, ok := hostingTenantID(w, r)
	if !ok {
		return
	}
	members, err := s.tenants.Members(r.Context(), user, id)
	if err != nil {
		s.writeTeamError(w, r, "list team members", err)
		return
	}
	writeJSON(w, http.StatusOK, members)
}

func (s *Service) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	id, targetID, ok := teamAndUser(w, r)
	if !ok {
		return
	}
	if err := s.tenants.RemoveMember(r.Context(), user, id, targetID); err != nil {
		s.writeTeamError(w, r, "remove team member", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleSetMemberRole(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	id, targetID, ok := teamAndUser(w, r)
	if !ok {
		return
	}
	var form memberRoleForm
	if err := decodeStrict(r, &form); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if err := s.tenants.SetRole(r.Context(), user, id, targetID, tenant.Role(form.Role)); err != nil {
		s.writeTeamError(w, r, "set team member role", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleTransferOwnership(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	id, ok := hostingTenantID(w, r)
	if !ok {
		return
	}
	var form transferForm
	if err := decodeStrict(r, &form); err != nil || form.UserID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if err := s.tenants.Transfer(r.Context(), user, id, form.UserID); err != nil {
		s.writeTeamError(w, r, "transfer team ownership", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// teamAndUser parses the {id} and {userID} path values, answering 404 for
// anything that is not a positive integer.
func teamAndUser(w http.ResponseWriter, r *http.Request) (int64, int64, bool) {
	id, ok := hostingTenantID(w, r)
	if !ok {
		return 0, 0, false
	}
	targetID, err := strconv.ParseInt(r.PathValue("userID"), 10, 64)
	if err != nil || targetID <= 0 {
		http.NotFound(w, r)
		return 0, 0, false
	}
	return id, targetID, true
}

// writeTeamError maps a team error to a status. A non-member is never told the
// team exists (404); a member without the role gets 403; a broken invariant
// such as removing the last owner is 409.
func (s *Service) writeTeamError(w http.ResponseWriter, r *http.Request, action string, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, tenant.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, store.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid request")
	case errors.Is(err, store.ErrAlreadyMember):
		writeError(w, http.StatusConflict, "already a member")
	case errors.Is(err, store.ErrLastOwner):
		writeError(w, http.StatusConflict, "the team must keep an owner")
	default:
		s.log.Warn(action, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
	}
}
