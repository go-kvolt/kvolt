package middleware

import (
	"fmt"

	"github.com/go-kvolt/kvolt/v2/context"
	"github.com/go-kvolt/kvolt/v2/pkg/httperr"
)

// PermissionChecker decides whether the current request has a permission.
// Return (false, nil) for deny; (false, err) for checker failure (mapped to 500).
type PermissionChecker func(c *context.Context, permission string) (bool, error)

// PermissionResolver returns the permission the current request needs, for routes
// where it depends on the request (for example on a path parameter such as the
// record type). An empty permission with a nil error denies the request (403).
// A returned *httperr.Error is sent as is (for example 404 for an unknown record
// type); any other error answers 500.
type PermissionResolver func(c *context.Context) (string, error)

// PermissionsResolver is like PermissionResolver but returns several permissions.
// An empty list with a nil error denies the request (403).
type PermissionsResolver func(c *context.Context) ([]string, error)

// RequirePermission allows the request only when check(permission) is true.
func RequirePermission(permission string, check PermissionChecker) func(c *context.Context) error {
	return requirePermissions(check, true, permission)
}

// RequireAnyPermission allows when any listed permission passes.
func RequireAnyPermission(check PermissionChecker, permissions ...string) func(c *context.Context) error {
	return requirePermissions(check, false, permissions...)
}

// RequireAllPermissions allows when every listed permission passes.
func RequireAllPermissions(check PermissionChecker, permissions ...string) func(c *context.Context) error {
	return requirePermissions(check, true, permissions...)
}

// RequirePermissionFrom resolves the required permission for each request with
// resolve, then allows the request only when check(permission) is true.
//
//	g := app.Group("/records")
//	g.Use(middleware.RequirePermissionFrom(func(c *context.Context) (string, error) {
//	    return "records." + c.Param("type") + ".read", nil
//	}, check))
//	g.GET("/:type", list)
//
// Group middleware runs after routing, so route parameters are available.
func RequirePermissionFrom(resolve PermissionResolver, check PermissionChecker) func(c *context.Context) error {
	if resolve == nil {
		panic("middleware: PermissionResolver is required")
	}
	return requireResolvedPermissions(check, true, func(c *context.Context) ([]string, error) {
		p, err := resolve(c)
		if err != nil || p == "" {
			return nil, err
		}
		return []string{p}, nil
	})
}

// RequireAnyPermissionFrom resolves the permissions for each request and allows
// it when any of them passes.
func RequireAnyPermissionFrom(resolve PermissionsResolver, check PermissionChecker) func(c *context.Context) error {
	if resolve == nil {
		panic("middleware: PermissionsResolver is required")
	}
	return requireResolvedPermissions(check, false, resolve)
}

// RequireAllPermissionsFrom resolves the permissions for each request and allows
// it when every one of them passes.
func RequireAllPermissionsFrom(resolve PermissionsResolver, check PermissionChecker) func(c *context.Context) error {
	if resolve == nil {
		panic("middleware: PermissionsResolver is required")
	}
	return requireResolvedPermissions(check, true, resolve)
}

func requirePermissions(check PermissionChecker, all bool, permissions ...string) func(c *context.Context) error {
	if check == nil {
		panic("middleware: PermissionChecker is required")
	}
	if len(permissions) == 0 {
		panic("middleware: at least one permission is required")
	}

	return func(c *context.Context) error {
		if c == nil {
			return nil
		}
		return checkPermissions(c, check, all, permissions)
	}
}

func requireResolvedPermissions(check PermissionChecker, all bool, resolve PermissionsResolver) func(c *context.Context) error {
	if check == nil {
		panic("middleware: PermissionChecker is required")
	}

	return func(c *context.Context) error {
		if c == nil {
			return nil
		}
		var (
			permissions []string
			err         error
		)
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("permission resolver panic: %v", r)
				}
			}()
			permissions, err = resolve(c)
		}()
		if err != nil {
			if he, ok := httperr.As(err); ok {
				return writeMiddlewareError(c, he)
			}
			return httperr.Internal("permission check failed")
		}
		// Fail closed: a request whose permission cannot be named is not allowed.
		valid := permissions[:0:0]
		for _, p := range permissions {
			if p != "" {
				valid = append(valid, p)
			}
		}
		if len(valid) == 0 {
			return writeMiddlewareError(c, httperr.Forbidden("forbidden", "insufficient permissions"))
		}
		return checkPermissions(c, check, all, valid)
	}
}

// checkPermissions runs check for each permission and continues the chain when
// all (or any, when all is false) of them pass.
func checkPermissions(c *context.Context, check PermissionChecker, all bool, permissions []string) error {
	allowed := all
	for _, p := range permissions {
		var (
			ok  bool
			err error
		)
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("permission check panic: %v", r)
				}
			}()
			ok, err = check(c, p)
		}()
		if err != nil {
			return httperr.Internal("permission check failed")
		}
		if all && !ok {
			allowed = false
			break
		}
		if !all && ok {
			allowed = true
			break
		}
	}
	if !allowed {
		return writeMiddlewareError(c, httperr.Forbidden("forbidden", "insufficient permissions"))
	}
	c.Next()
	return nil
}
