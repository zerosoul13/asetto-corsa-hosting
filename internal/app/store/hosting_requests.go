package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var (
	// ErrConflict means the write conflicts with existing state: a tenant
	// already has a pending hosting request, or the request was already decided.
	ErrConflict = errors.New("store: conflict")
	// ErrInvalid means an argument failed validation before reaching the database.
	ErrInvalid = errors.New("store: invalid input")
)

// Hosting request states.
const (
	StatePending  = "pending"
	StateApproved = "approved"
	StateDenied   = "denied"
)

// maxPurposeRunes bounds the purpose text; migration 0005 repeats the limit.
const maxPurposeRunes = 500

// AllowedRegions is the fixed list of regions a hosting request may name;
// migration 0005 repeats it as a CHECK constraint.
var AllowedRegions = []string{"us-east", "us-west", "eu-west", "eu-central", "ap-southeast"}

// HostingRequest is a tenant's request for hosting access and its decision.
type HostingRequest struct {
	ID          int64      `json:"id"`
	TenantID    int64      `json:"tenant_id"`
	RequestedBy int64      `json:"requested_by"`
	Purpose     string     `json:"purpose"`
	Region      string     `json:"region"`
	State       string     `json:"state"`
	DecidedBy   *int64     `json:"decided_by,omitempty"`
	DecidedAt   *time.Time `json:"decided_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// ValidHostingState reports whether state is one of the three request states.
func ValidHostingState(state string) bool {
	return state == StatePending || state == StateApproved || state == StateDenied
}

// ValidateHostingRequest checks a purpose and region the way the API does.
func ValidateHostingRequest(purpose, region string) error {
	if strings.TrimSpace(purpose) == "" || len([]rune(purpose)) > maxPurposeRunes {
		return fmt.Errorf("%w: purpose must contain 1 to %d characters", ErrInvalid, maxPurposeRunes)
	}
	if !slices.Contains(AllowedRegions, region) {
		return fmt.Errorf("%w: unknown region", ErrInvalid)
	}
	return nil
}

// CreateHostingRequest records a pending request for the tenant. It returns
// ErrInvalid for a bad purpose or region and ErrConflict when the tenant
// already has a pending request.
func (s *Store) CreateHostingRequest(ctx context.Context, tenantID, requestedBy int64, purpose, region string) (HostingRequest, error) {
	if err := ValidateHostingRequest(purpose, region); err != nil {
		return HostingRequest{}, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	var id int64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO hosting_requests
			(tenant_id, requested_by, purpose, region, state, created_at)
		VALUES (?, ?, ?, ?, 'pending', ?) RETURNING id`,
		tenantID, requestedBy, purpose, region, now.Unix()).Scan(&id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return HostingRequest{}, ErrConflict
		}
		return HostingRequest{}, fmt.Errorf("create hosting request: %w", err)
	}
	return HostingRequest{
		ID: id, TenantID: tenantID, RequestedBy: requestedBy, Purpose: purpose,
		Region: region, State: "pending", CreatedAt: now,
	}, nil
}

// ListTenantHostingRequests returns one tenant's requests, newest first.
func (s *Store) ListTenantHostingRequests(ctx context.Context, tenantID int64) ([]HostingRequest, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, tenant_id, requested_by, purpose, region, state, decided_by, decided_at, created_at
		FROM hosting_requests WHERE tenant_id = ? ORDER BY id DESC`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list tenant hosting requests: %w", err)
	}
	return scanHostingRequests(rows)
}

// ListHostingRequests returns requests in a state (all states when empty),
// newest first.
func (s *Store) ListHostingRequests(ctx context.Context, state string) ([]HostingRequest, error) {
	if state != "" && !ValidHostingState(state) {
		return nil, fmt.Errorf("%w: unknown state", ErrInvalid)
	}
	var (
		rows *sql.Rows
		err  error
	)
	if state == "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, tenant_id, requested_by, purpose, region, state, decided_by, decided_at, created_at
			FROM hosting_requests ORDER BY id DESC`)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, tenant_id, requested_by, purpose, region, state, decided_by, decided_at, created_at
			FROM hosting_requests WHERE state = ? ORDER BY id DESC`, state)
	}
	if err != nil {
		return nil, fmt.Errorf("list hosting requests: %w", err)
	}
	return scanHostingRequests(rows)
}

// HostingRequestView is a hosting request with the display names the platform
// admin screen shows beside it. Embedded fields keep the JSON shape of
// HostingRequest.
type HostingRequestView struct {
	HostingRequest
	TenantName      string
	RequestedByName string
}

// hostingViewSelect reads a request with its tenant's name and its requester's
// display name, falling back to the email when the name is empty.
const hostingViewSelect = `
	SELECT h.id, h.tenant_id, h.requested_by, h.purpose, h.region, h.state,
	       h.decided_by, h.decided_at, h.created_at, t.name,
	       COALESCE(NULLIF(u.name, ''), u.email)
	FROM hosting_requests h
	JOIN tenants t ON t.id = h.tenant_id
	JOIN users u ON u.id = h.requested_by`

// ListHostingRequestViews returns requests in a state (all states when empty),
// newest first, each with the names an admin needs to decide it.
func (s *Store) ListHostingRequestViews(ctx context.Context, state string) ([]HostingRequestView, error) {
	query, args, err := hostingViewQuery(state)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list hosting request views: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]HostingRequestView, 0)
	for rows.Next() {
		view, scanErr := scanHostingRequestView(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan hosting request view: %w", scanErr)
		}
		out = append(out, view)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read hosting request views: %w", err)
	}
	return out, nil
}

// hostingViewQuery builds the listing query for a state, refusing a state that
// is not one of the three the schema allows.
func hostingViewQuery(state string) (string, []any, error) {
	if state == "" {
		return hostingViewSelect + ` ORDER BY h.id DESC`, nil, nil
	}
	if !ValidHostingState(state) {
		return "", nil, fmt.Errorf("%w: unknown state", ErrInvalid)
	}
	return hostingViewSelect + ` WHERE h.state = ? ORDER BY h.id DESC`, []any{state}, nil
}

// HostingRequestViewByID returns one request with its display names, or
// ErrNotFound.
func (s *Store) HostingRequestViewByID(ctx context.Context, id int64) (HostingRequestView, error) {
	view, err := scanHostingRequestView(s.db.QueryRowContext(ctx, hostingViewSelect+` WHERE h.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return HostingRequestView{}, ErrNotFound
	}
	if err != nil {
		return HostingRequestView{}, fmt.Errorf("get hosting request view: %w", err)
	}
	return view, nil
}

func scanHostingRequestView(row hostingRow) (HostingRequestView, error) {
	var view HostingRequestView
	var created int64
	var decidedBy, decidedAt sql.NullInt64
	if err := row.Scan(
		&view.ID, &view.TenantID, &view.RequestedBy, &view.Purpose, &view.Region,
		&view.State, &decidedBy, &decidedAt, &created, &view.TenantName, &view.RequestedByName,
	); err != nil {
		return HostingRequestView{}, err
	}
	view.CreatedAt = time.Unix(created, 0).UTC()
	if decidedBy.Valid {
		view.DecidedBy = &decidedBy.Int64
	}
	if decidedAt.Valid {
		t := time.Unix(decidedAt.Int64, 0).UTC()
		view.DecidedAt = &t
	}
	return view, nil
}

func scanHostingRequests(rows *sql.Rows) ([]HostingRequest, error) {
	defer func() { _ = rows.Close() }()
	out := make([]HostingRequest, 0)
	for rows.Next() {
		request, err := scanHostingRequest(rows)
		if err != nil {
			return nil, fmt.Errorf("scan hosting request: %w", err)
		}
		out = append(out, request)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read hosting requests: %w", err)
	}
	return out, nil
}

const hostingColumns = `id, tenant_id, requested_by, purpose, region, state, decided_by, decided_at, created_at`

type hostingRow interface {
	Scan(...any) error
}

func scanHostingRequest(row hostingRow) (HostingRequest, error) {
	var request HostingRequest
	var created int64
	var decidedBy sql.NullInt64
	var decidedAt sql.NullInt64
	if err := row.Scan(
		&request.ID, &request.TenantID, &request.RequestedBy, &request.Purpose,
		&request.Region, &request.State, &decidedBy, &decidedAt, &created,
	); err != nil {
		return HostingRequest{}, err
	}
	request.CreatedAt = time.Unix(created, 0).UTC()
	if decidedBy.Valid {
		request.DecidedBy = &decidedBy.Int64
	}
	if decidedAt.Valid {
		t := time.Unix(decidedAt.Int64, 0).UTC()
		request.DecidedAt = &t
	}
	return request, nil
}

// DecideHostingRequest moves a pending request to approved or denied in one
// guarded UPDATE, so two concurrent decisions cannot both win. It returns
// ErrNotFound for an unknown id and ErrConflict when the request is no longer
// pending.
func (s *Store) DecideHostingRequest(ctx context.Context, id, decidedBy int64, state string, now time.Time) (HostingRequest, error) {
	if state != StateApproved && state != StateDenied {
		return HostingRequest{}, fmt.Errorf("%w: unknown decision", ErrInvalid)
	}
	row := s.db.QueryRowContext(ctx, `
		UPDATE hosting_requests SET state = ?, decided_by = ?, decided_at = ?
		WHERE id = ? AND state = 'pending'
		RETURNING `+hostingColumns, state, decidedBy, now.Unix(), id)
	request, err := scanHostingRequest(row)
	if err == nil {
		return request, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return HostingRequest{}, fmt.Errorf("decide hosting request: %w", err)
	}
	var exists bool
	if err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM hosting_requests WHERE id = ?)`, id).Scan(&exists); err != nil {
		return HostingRequest{}, fmt.Errorf("check hosting request: %w", err)
	}
	if !exists {
		return HostingRequest{}, ErrNotFound
	}
	return HostingRequest{}, ErrConflict
}
