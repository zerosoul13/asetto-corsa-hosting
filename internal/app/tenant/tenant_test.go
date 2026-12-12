package tenant_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

var storeTestTime = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

func tenantFixture(t *testing.T) (*store.Store, string, store.User) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "appd.db")
	st, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err = st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	user, err := st.ResolveUser(context.Background(), "https://idp.example", "subject", "", "Driver", storeTestTime)
	if err != nil {
		t.Fatal(err)
	}
	return st, path, user
}

func TestEnsurePersonalCreatesOneOwnerTenantAndNoHosts(t *testing.T) {
	st, path, user := tenantFixture(t)
	svc := tenant.New(st)
	for range 2 {
		if err := svc.EnsurePersonal(context.Background(), user); err != nil {
			t.Fatal(err)
		}
	}
	got, err := svc.List(context.Background(), user)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "Personal" || got[0].Kind != tenant.Personal || got[0].Role != tenant.Owner {
		t.Fatalf("tenants = %+v, want one personal tenant with owner role", got)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var hosts int
	if err = db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM agents`).Scan(&hosts); err != nil {
		t.Fatal(err)
	}
	if hosts != 0 {
		t.Fatalf("new personal tenant has %d hosts, want 0", hosts)
	}
}

func TestConcurrentFirstSignInCreatesOnePersonalTenant(t *testing.T) {
	st, path, user := tenantFixture(t)
	svc := tenant.New(st)
	const callers = 24
	start := make(chan struct{})
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- svc.EnsurePersonal(context.Background(), user)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("EnsurePersonal: %v", err)
		}
	}
	got, err := svc.List(context.Background(), user)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Role != tenant.Owner {
		t.Fatalf("tenants after concurrent sign-in = %+v, want exactly one owner tenant", got)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var count int
	if err = db.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM tenants WHERE kind = 'personal'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("personal tenant rows after concurrent sign-in = %d, want 1", count)
	}
}

func TestAuthorizeUsesDatabaseRoleAndOrdersRoles(t *testing.T) {
	st, path, user := tenantFixture(t)
	svc := tenant.New(st)
	if err := svc.EnsurePersonal(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	tenants, err := svc.List(context.Background(), user)
	if err != nil || len(tenants) != 1 {
		t.Fatalf("List = %+v, %v", tenants, err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	tests := []struct {
		role       tenant.Role
		minimum    tenant.Role
		authorized bool
	}{
		{tenant.Owner, tenant.Owner, true},
		{tenant.Owner, tenant.Admin, true},
		{tenant.Owner, tenant.Member, true},
		{tenant.Admin, tenant.Owner, false},
		{tenant.Admin, tenant.Admin, true},
		{tenant.Admin, tenant.Member, true},
		{tenant.Member, tenant.Owner, false},
		{tenant.Member, tenant.Admin, false},
		{tenant.Member, tenant.Member, true},
	}
	for _, tt := range tests {
		t.Run(string(tt.role)+"-at-least-"+string(tt.minimum), func(t *testing.T) {
			if _, updateErr := db.ExecContext(context.Background(), `UPDATE memberships SET role = ? WHERE user_id = ? AND tenant_id = ?`,
				string(tt.role), user.ID, tenants[0].ID); updateErr != nil {
				t.Fatal(updateErr)
			}
			role, authErr := svc.Authorize(context.Background(), user, tenants[0].ID, tt.minimum)
			if tt.authorized {
				if authErr != nil || role != tt.role {
					t.Fatalf("Authorize = %q, %v; want %q, nil", role, authErr, tt.role)
				}
			} else if !errors.Is(authErr, tenant.ErrForbidden) {
				t.Fatalf("Authorize error = %v, want forbidden", authErr)
			}
		})
	}
}
