package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestHostingRequestLifecycle(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice := newUser(t, s, "alice")
	if err := s.EnsurePersonalTenant(ctx, alice); err != nil {
		t.Fatal(err)
	}
	tenant, err := s.TenantForUser(ctx, alice.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0).UTC()

	request, err := s.CreateHostingRequest(ctx, tenant.Tenant.ID, alice.ID, "Friday club racing", "us-east")
	if err != nil {
		t.Fatal(err)
	}
	if request.State != "pending" || request.Purpose != "Friday club racing" || request.Region != "us-east" {
		t.Fatalf("request = %+v", request)
	}
	if _, err = s.CreateHostingRequest(ctx, tenant.Tenant.ID, alice.ID, "duplicate", "us-west"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate err = %v, want ErrConflict", err)
	}
	list, err := s.ListTenantHostingRequests(ctx, tenant.Tenant.ID)
	if err != nil || len(list) != 1 || list[0].ID != request.ID {
		t.Fatalf("tenant list = %+v, %v", list, err)
	}
	pending, err := s.ListHostingRequests(ctx, "pending")
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	approved, err := s.DecideHostingRequest(ctx, request.ID, alice.ID, "approved", now)
	if err != nil {
		t.Fatal(err)
	}
	if approved.State != "approved" || approved.DecidedBy == nil || *approved.DecidedBy != alice.ID || approved.DecidedAt == nil {
		t.Fatalf("approved = %+v", approved)
	}
	if _, err = s.DecideHostingRequest(ctx, request.ID, alice.ID, "denied", now); !errors.Is(err, ErrConflict) {
		t.Fatalf("second decision err = %v, want ErrConflict", err)
	}
	state, err := s.ListTenantHostingRequests(ctx, tenant.Tenant.ID)
	if err != nil || len(state) != 1 || state[0].State != "approved" {
		t.Fatalf("server state = %+v, %v", state, err)
	}
}

func TestHostingRequestStoreMethodsFailLoudlyWhenClosed(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateHostingRequest(ctx, 1, 1, "purpose", "us-east"); err == nil {
		t.Error("CreateHostingRequest succeeded")
	}
	if _, err := s.ListTenantHostingRequests(ctx, 1); err == nil {
		t.Error("ListTenantHostingRequests succeeded")
	}
	if _, err := s.ListHostingRequests(ctx, "pending"); err == nil {
		t.Error("ListHostingRequests succeeded")
	}
	if _, err := s.DecideHostingRequest(ctx, 1, 1, "approved", time.Now()); err == nil {
		t.Error("DecideHostingRequest succeeded")
	}
}

func TestHostingRequestValidation(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice := newUser(t, s, "alice")
	if err := s.EnsurePersonalTenant(ctx, alice); err != nil {
		t.Fatal(err)
	}
	m, err := s.TenantForUser(ctx, alice.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct{ purpose, region string }{
		"empty purpose":      {"", "us-east"},
		"blank purpose":      {"   ", "us-east"},
		"purpose too long":   {strings.Repeat("a", 501), "us-east"},
		"unknown region":     {"racing", "mars-north"},
		"empty region":       {"racing", ""},
		"region wrong case":  {"racing", "US-EAST"},
		"region has padding": {"racing", " us-east"},
	}
	for name, tc := range tests {
		if _, err := s.CreateHostingRequest(ctx, m.Tenant.ID, alice.ID, tc.purpose, tc.region); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := s.CreateHostingRequest(ctx, m.Tenant.ID, alice.ID, strings.Repeat("é", 500), "eu-west"); err != nil {
		t.Errorf("500 multi-byte characters rejected: %v", err)
	}
}

func TestHostingRequestDecisionsAndListing(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob := newUser(t, s, "alice"), newUser(t, s, "bob")
	var tenants []int64
	for _, u := range []User{alice, bob} {
		if err := s.EnsurePersonalTenant(ctx, u); err != nil {
			t.Fatal(err)
		}
		m, err := s.TenantForUser(ctx, u.ID, int64(len(tenants)+1))
		if err != nil {
			t.Fatal(err)
		}
		tenants = append(tenants, m.Tenant.ID)
	}
	now := time.Unix(1700000000, 0).UTC()
	first, err := s.CreateHostingRequest(ctx, tenants[0], alice.ID, "first", "us-east")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateHostingRequest(ctx, tenants[1], bob.ID, "bob's", "eu-west")
	if err != nil {
		t.Fatal(err)
	}
	denied, err := s.DecideHostingRequest(ctx, first.ID, bob.ID, "denied", now)
	if err != nil || denied.State != "denied" || denied.DecidedAt == nil || !denied.DecidedAt.Equal(now) {
		t.Fatalf("denied = %+v, %v", denied, err)
	}
	again, err := s.CreateHostingRequest(ctx, tenants[0], alice.ID, "second try", "us-west")
	if err != nil {
		t.Fatalf("a new request after a decision: %v", err)
	}
	mine, err := s.ListTenantHostingRequests(ctx, tenants[0])
	if err != nil || len(mine) != 2 || mine[0].ID != again.ID {
		t.Fatalf("tenant list = %+v, %v", mine, err)
	}
	for _, r := range mine {
		if r.TenantID != tenants[0] {
			t.Fatalf("tenant list leaked %+v", r)
		}
	}
	all, err := s.ListHostingRequests(ctx, "")
	if err != nil || len(all) != 3 {
		t.Fatalf("all = %+v, %v", all, err)
	}
	pending, err := s.ListHostingRequests(ctx, "pending")
	if err != nil || len(pending) != 2 || pending[0].ID != again.ID || pending[1].ID != other.ID {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if _, err = s.ListHostingRequests(ctx, "bogus"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bogus state err = %v, want ErrInvalid", err)
	}
	if _, err = s.DecideHostingRequest(ctx, other.ID, bob.ID, "pending", now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("decision to pending err = %v, want ErrInvalid", err)
	}
	if _, err = s.DecideHostingRequest(ctx, 9999, bob.ID, "approved", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id err = %v, want ErrNotFound", err)
	}
	empty, err := s.ListTenantHostingRequests(ctx, 9999)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty list = %#v, %v (want a non-nil empty slice so JSON is [])", empty, err)
	}
}

func TestHostingRequestSchemaEnforcesItsOwnRules(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice := newUser(t, s, "alice")
	if err := s.EnsurePersonalTenant(ctx, alice); err != nil {
		t.Fatal(err)
	}
	m, err := s.TenantForUser(ctx, alice.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO hosting_requests (tenant_id, requested_by, purpose, region, state, created_at) VALUES (?, ?, ?, ?, ?, 0)`
	for name, args := range map[string][]any{
		"long purpose":   {m.Tenant.ID, alice.ID, strings.Repeat("a", 501), "us-east", "pending"},
		"bad region":     {m.Tenant.ID, alice.ID, "x", "nowhere", "pending"},
		"bad state":      {m.Tenant.ID, alice.ID, "x", "us-east", "weird"},
		"unknown owner":  {m.Tenant.ID, 9999, "x", "us-east", "pending"},
		"unknown tenant": {9999, alice.ID, "x", "us-east", "pending"},
	} {
		if _, err := s.db.ExecContext(ctx, insert, args...); err == nil {
			t.Errorf("%s: insert succeeded", name)
		}
	}
	if _, err := s.db.ExecContext(ctx, insert, m.Tenant.ID, alice.ID, "ok", "us-east", "pending"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, insert, m.Tenant.ID, alice.ID, "dup", "us-east", "pending"); err == nil {
		t.Error("second pending request for the tenant accepted by the schema")
	}
}
