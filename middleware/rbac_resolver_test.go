package middleware

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-kvolt/kvolt/v2/context"
	"github.com/go-kvolt/kvolt/v2/pkg/httperr"
	"github.com/go-kvolt/kvolt/v2/router"
)

func runPermMW(t *testing.T, mw func(*context.Context) error, setup func(*context.Context)) (*httptest.ResponseRecorder, bool, error) {
	t.Helper()
	w := httptest.NewRecorder()
	c := context.New(w, httptest.NewRequest("GET", "/", nil))
	if setup != nil {
		setup(c)
	}
	hit := false
	c.Handlers = []context.HandlerFunc{func(c *context.Context) error {
		hit = true
		return c.String(200, "ok")
	}}
	err := mw(c)
	return w, hit, err
}

func TestRequirePermissionFrom(t *testing.T) {
	granted := map[string]bool{"records.invoice.read": true}
	check := func(c *context.Context, perm string) (bool, error) { return granted[perm], nil }
	resolve := func(c *context.Context) (string, error) {
		v, _ := c.Get("type")
		s, _ := v.(string)
		return "records." + s + ".read", nil
	}
	mw := RequirePermissionFrom(resolve, check)

	w, hit, _ := runPermMW(t, mw, func(c *context.Context) { c.Set("type", "invoice") })
	if !hit || w.Code != 200 {
		t.Fatalf("allow: hit=%v code=%d", hit, w.Code)
	}
	w, hit, _ = runPermMW(t, mw, func(c *context.Context) { c.Set("type", "salary") })
	if hit || w.Code != 403 {
		t.Fatalf("deny: hit=%v code=%d", hit, w.Code)
	}
}

func TestRequirePermissionFrom_WithRouteParam(t *testing.T) {
	check := func(c *context.Context, perm string) (bool, error) { return perm == "records.invoice.read", nil }
	mw := RequirePermissionFrom(func(c *context.Context) (string, error) {
		return "records." + c.Param("type") + ".read", nil
	}, check)
	for typ, want := range map[string]int{"invoice": 200, "payroll": 403} {
		w, _, _ := runPermMW(t, mw, func(c *context.Context) {
			c.Params = router.Params{{Key: "type", Value: typ}}
		})
		if w.Code != want {
			t.Fatalf("%s: want %d got %d", typ, want, w.Code)
		}
	}
}

func TestRequirePermissionFrom_EmptyFailsClosed(t *testing.T) {
	checked := false
	check := func(c *context.Context, perm string) (bool, error) { checked = true; return true, nil }
	mw := RequirePermissionFrom(func(c *context.Context) (string, error) { return "", nil }, check)
	w, hit, _ := runPermMW(t, mw, nil)
	if hit || checked || w.Code != 403 {
		t.Fatalf("hit=%v checked=%v code=%d", hit, checked, w.Code)
	}
}

func TestRequirePermissionFrom_ResolverErrors(t *testing.T) {
	check := func(c *context.Context, perm string) (bool, error) { return true, nil }

	// httperr from the resolver is sent as is.
	mw := RequirePermissionFrom(func(c *context.Context) (string, error) {
		return "", httperr.New(http.StatusNotFound, "unknown_record_type", "no such record type")
	}, check)
	w, hit, _ := runPermMW(t, mw, nil)
	if hit || w.Code != 404 {
		t.Fatalf("httperr: hit=%v code=%d", hit, w.Code)
	}

	// Any other error is a 500.
	mw = RequirePermissionFrom(func(c *context.Context) (string, error) { return "", errors.New("db down") }, check)
	_, hit, err := runPermMW(t, mw, nil)
	he, ok := httperr.As(err)
	if hit || !ok || he.Status != 500 {
		t.Fatalf("plain error: hit=%v err=%v", hit, err)
	}

	// A panicking resolver is a 500, not a crash.
	mw = RequirePermissionFrom(func(c *context.Context) (string, error) { panic("boom") }, check)
	_, hit, err = runPermMW(t, mw, nil)
	he, ok = httperr.As(err)
	if hit || !ok || he.Status != 500 {
		t.Fatalf("panic: hit=%v err=%v", hit, err)
	}
}

func TestRequirePermissionFrom_CheckerError(t *testing.T) {
	mw := RequirePermissionFrom(
		func(c *context.Context) (string, error) { return "p", nil },
		func(c *context.Context, perm string) (bool, error) { return false, errors.New("db") },
	)
	_, hit, err := runPermMW(t, mw, nil)
	if hit || err == nil {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
}

func TestRequireAnyAndAllPermissionsFrom(t *testing.T) {
	granted := map[string]bool{"a": true, "b": true}
	check := func(c *context.Context, perm string) (bool, error) { return granted[perm], nil }
	list := func(perms ...string) PermissionsResolver {
		return func(c *context.Context) ([]string, error) { return perms, nil }
	}

	cases := []struct {
		name string
		mw   func(*context.Context) error
		want int
	}{
		{"any one granted", RequireAnyPermissionFrom(list("x", "b"), check), 200},
		{"any none granted", RequireAnyPermissionFrom(list("x", "y"), check), 403},
		{"all granted", RequireAllPermissionsFrom(list("a", "b"), check), 200},
		{"all one missing", RequireAllPermissionsFrom(list("a", "x"), check), 403},
		{"empty list", RequireAnyPermissionFrom(list(), check), 403},
		{"only blanks", RequireAllPermissionsFrom(list("", ""), check), 403},
		{"blanks skipped", RequireAllPermissionsFrom(list("", "a"), check), 200},
	}
	for _, tc := range cases {
		w, _, _ := runPermMW(t, tc.mw, nil)
		if w.Code != tc.want {
			t.Fatalf("%s: want %d got %d", tc.name, tc.want, w.Code)
		}
	}
}

func TestRequirePermissionFrom_NilContext(t *testing.T) {
	mw := RequirePermissionFrom(func(c *context.Context) (string, error) { return "p", nil },
		func(c *context.Context, perm string) (bool, error) { return true, nil })
	if err := mw(nil); err != nil {
		t.Fatal(err)
	}
}

func TestRequirePermissionFrom_Panics(t *testing.T) {
	check := func(c *context.Context, perm string) (bool, error) { return true, nil }
	mustPanic := func(name string, f func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatalf("%s: expected panic", name)
			}
		}()
		f()
	}
	mustPanic("nil resolver", func() { RequirePermissionFrom(nil, check) })
	mustPanic("nil any resolver", func() { RequireAnyPermissionFrom(nil, check) })
	mustPanic("nil all resolver", func() { RequireAllPermissionsFrom(nil, check) })
	mustPanic("nil checker", func() {
		RequirePermissionFrom(func(c *context.Context) (string, error) { return "p", nil }, nil)
	})
}
