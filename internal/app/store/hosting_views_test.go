package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// viewStore returns a migrated store and one tenant's id for view tests.
func viewStore(t *testing.T) (*Store, int64, User) {
	t.Helper()
	s, _ := openTemp(t)
	ctx := context.Background()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	alice, err := s.ResolveUser(ctx, "https://idp.test", "alice", "alice@example.com", "Alice", t0)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.EnsurePersonalTenant(ctx, alice); err != nil {
		t.Fatal(err)
	}
	m, err := s.TenantForUser(ctx, alice.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	return s, m.Tenant.ID, alice
}

func TestListHostingRequestViewsCarriesNamesAndFilters(t *testing.T) {
	ctx := context.Background()
	s, tenantID, alice := viewStore(t)
	first, err := s.CreateHostingRequest(ctx, tenantID, alice.ID, "Friday club racing", "us-east")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0).UTC()
	if _, err = s.DecideHostingRequest(ctx, first.ID, alice.ID, StateApproved, now); err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateHostingRequest(ctx, tenantID, alice.ID, "again", "eu-west")
	if err != nil {
		t.Fatal(err)
	}

	views, err := s.ListHostingRequestViews(ctx, StatePending)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].ID != second.ID {
		t.Fatalf("pending views = %+v", views)
	}
	if views[0].TenantName != "Personal" || views[0].RequestedByName != "Alice" {
		t.Errorf("view names = %q / %q", views[0].TenantName, views[0].RequestedByName)
	}

	approved, err := s.ListHostingRequestViews(ctx, StateApproved)
	if err != nil || len(approved) != 1 || approved[0].ID != first.ID || approved[0].DecidedAt == nil {
		t.Fatalf("approved views = %+v, %v", approved, err)
	}
	all, err := s.ListHostingRequestViews(ctx, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("all views = %+v, %v", all, err)
	}
	if _, err = s.ListHostingRequestViews(ctx, "bogus"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bogus state err = %v, want ErrInvalid", err)
	}
	empty, err := s.ListHostingRequestViews(ctx, StateDenied)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty views = %#v, %v (want non-nil empty)", empty, err)
	}
}

func TestHostingRequestViewByID(t *testing.T) {
	ctx := context.Background()
	s, tenantID, alice := viewStore(t)
	request, err := s.CreateHostingRequest(ctx, tenantID, alice.ID, "A club server", "us-west")
	if err != nil {
		t.Fatal(err)
	}
	view, err := s.HostingRequestViewByID(ctx, request.ID)
	if err != nil || view.ID != request.ID || view.Purpose != "A club server" || view.TenantName != "Personal" {
		t.Fatalf("view = %+v, %v", view, err)
	}
	if _, err = s.HostingRequestViewByID(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id err = %v, want ErrNotFound", err)
	}
}

func TestHostingRequestViewsFailWhenTheDatabaseIsClosed(t *testing.T) {
	ctx := context.Background()
	s, _, _ := viewStore(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListHostingRequestViews(ctx, StatePending); err == nil || errors.Is(err, ErrInvalid) {
		t.Errorf("ListHostingRequestViews err = %v, want a read error", err)
	}
	if _, err := s.HostingRequestViewByID(ctx, 1); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("HostingRequestViewByID err = %v, want a read error", err)
	}
}
