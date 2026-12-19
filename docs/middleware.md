# Middleware Guide 🛡️

Middleware function with the signature `func(c *context.Context) error`.

## Built-in Middleware

KVolt comes with a standard library of middleware ready to use.

### 1. Logger
Asynchronous, zero-blocking console logger.

```go
app.Use(middleware.Logger())

// JSON lines to a writer of your choice (default: standard output)
app.Use(middleware.LoggerWithConfig(middleware.LoggerConfig{Format: "json", Output: os.Stderr}))
```

The framework's own status lines ("KVolt is running on ...", "Shutting down server...",
queue and gRPC notices) are separate from the access log. Route them into your logger with:

```go
kvolt.SetLogFunc(func(msg string) { slog.Info(msg, "component", "kvolt") })
```

### 2. Recovery
Catches panics in your handlers and returns a 500 error instead of crashing the server.

```go
app.Use(middleware.Recovery())
```

For production you can disable stack trace logging with `RecoveryWithConfig`:

```go
app.Use(middleware.RecoveryWithConfig(middleware.RecoveryConfig{
    LogStackTrace: false, // set true in development only
}))
```

### 3. Gzip Compression
Compresses **large non-JSON** responses when the client sends `Accept-Encoding: gzip`.
JSON APIs and bodies under 1KB are skipped (CPU cost for tiny invoice/product JSON).

```go
app.Use(middleware.Gzip())
app.Use(middleware.GzipWithConfig(middleware.GzipConfig{
    MinSize:          2048,
    SkipContentTypes: nil, // compress JSON too
}))
```


### 4. CORS
```go
app.Use(middleware.CORS()) // Allow-Origin * (no credentials)

app.Use(middleware.CORSWithConfig(middleware.CORSConfig{
    AllowOrigins:     []string{"https://app.example.com"},
    AllowCredentials: true,
    MaxAge:           600,
}))
```

Never combine `AllowOrigins: ["*"]` with `AllowCredentials: true` (browsers reject it; KVolt disables credentials in that case).

### 5. Rate Limiter
In-process token bucket (default key: `ClientIP()` — set `Engine.TrustedProxies` behind a load balancer).
`MaxKeys` (default 10000) bounds memory if your `KeyFunc` is high-cardinality.
When the map is full, the **oldest** bucket is evicted (new clients are not 429'd just for being new):

```go
app.Use(middleware.Limiter(100, 200))

app.Use(middleware.LimiterWithConfig(middleware.LimiterConfig{
    RPS: 50, Burst: 100, MaxKeys: 10000,
    KeyFunc: func(c *context.Context) string {
        if k := c.Request.Header.Get("X-API-Key"); k != "" {
            return "key:" + k
        }
        return c.ClientIP()
    },
}))
```

Multi-instance Redis limiter (optional package):

```go
import "github.com/go-kvolt/kvolt/v2/middleware/redislimit"

app.Use(redislimit.New(rdb, 100, time.Second))
```

If Redis is unreachable the limiter answers 500, so nothing gets past it. Set
`redislimit.Config{FailOpen: true}` to let requests through instead; keep the default
on login and other abuse-sensitive routes.

### 5b. Metrics
In-process request counters (optional `OnRequest` hook for OTel):

```go
store := &middleware.MetricsStore{}
app.Use(middleware.Metrics(store))
app.GET("/metrics.json", func(c *context.Context) error {
    return c.JSON(200, store.Snapshot())
})
```

### 5c. Prometheus (optional package)
Does not pull `client_golang` unless imported:

```go
import kvprom "github.com/go-kvolt/kvolt/v2/middleware/prometheus"

app.Use(kvprom.Middleware())
app.GET("/metrics", kvprom.Handler())
```

### 5d. Tenant (multi-tenant helper)
Resolves a tenant id into `c.Keys["tenant_id"]` (header / route param / JWT claim / custom extractor):

```go
app.Use(middleware.Tenant(middleware.TenantConfig{
    Header:   "X-Tenant-ID",
    Required: true,
}))
// later: middleware.TenantID(c)
```

### 5e. RBAC helpers
Generic permission gates — you supply the checker (DB, JWT claims, etc.):

```go
check := func(c *context.Context, perm string) (bool, error) {
    // look up tenant + user permissions
    return perm == "inv.read", nil
}
g := app.Group("/stock")
g.Use(middleware.RequirePermission("inv.read", check))
g.GET("", handler)

w := app.Group("/stock")
w.Use(middleware.RequireAnyPermission(check, "inv.write", "inv.admin"))
w.POST("", handler)
```

When the permission depends on the request (for example a record type in the path), name it per request with `RequirePermissionFrom`. Group middleware runs after routing, so route parameters are available:

```go
records := app.Group("/records")
records.Use(middleware.RequirePermissionFrom(func(c *context.Context) (string, error) {
    typ := c.Param("type")
    if !knownRecordType(typ) {
        return "", httperr.New(404, "unknown_record_type", "no such record type")
    }
    return "records." + typ + ".read", nil
}, check))
records.GET("/:type", listRecords)
```

`RequireAnyPermissionFrom` and `RequireAllPermissionsFrom` take a resolver that returns several permissions. A resolver that returns no permission denies the request (403), an `*httperr.Error` from it is sent as is, and any other error answers 500. The fixed-permission helpers above are unchanged.

### 5f. Idempotency-Key
Replays prior responses for `Idempotency-Key` on POST/PUT/PATCH (memory store included; Redis for multi-instance):

```go
store := middleware.NewMemoryIdempotencyStore()
// Multi-instance:
// import "github.com/go-kvolt/kvolt/v2/middleware/redisidem"
// store := redisidem.New(rdb)
app.Use(middleware.Idempotency(middleware.IdempotencyConfig{Store: store, Required: true}))
```

Only final outcomes are stored: `5xx`, `408`, `425` and `429` responses are not, so a retry runs the handler again. Responses larger than `MaxResponseBytes` (default 1MB) are sent normally but not stored. Register `Idempotency` after `CORS` / `RequestID`; headers those set are not part of the stored response.

### 5g. Audit hook
Emits a structured event after each request (you persist/ship it):

```go
app.Use(middleware.Audit(middleware.AuditConfig{
    OnAudit: func(e middleware.AuditEvent) {
        log.Printf("audit method=%s path=%s tenant=%s status=%d actor=%s", e.Method, e.Path, e.TenantID, e.Status, e.Actor)
    },
    ActorFunc: func(c *context.Context) string { return "user-from-jwt" },
}))
```

### 5h. CSRF
Double-submit cookie protection for browser cookie sessions:

```go
app.Use(middleware.CSRF())
// or CSRFWithConfig(CSRFConfig{SkipPaths: []string{"/webhooks"}, InsecureCookie: true}) // local HTTP only
```

Safe methods set a `csrf_token` cookie when missing. Mutating methods require header `X-CSRF-Token` to match.
The cookie `Secure` flag is set automatically on HTTPS (TLS or trusted `X-Forwarded-Proto`); use `InsecureCookie` for plain local HTTP.

### 5i. Signed callbacks (webhooks)
Checks that a webhook or callback really came from the sender, using an HMAC of the raw body with a shared secret. Signatures are compared in constant time, and the body is restored so handlers can still `Bind`:

```go
hooks := app.Group("/hooks/payments")
hooks.Use(middleware.VerifySignature(middleware.SignatureConfig{
    Secrets:         [][]byte{[]byte(os.Getenv("PAYMENTS_WEBHOOK_SECRET"))},
    Header:          "X-Payments-Signature", // default X-Signature
    Prefix:          "sha256=",              // optional, removed before decoding
    TimestampHeader: "X-Payments-Timestamp", // optional, blocks replays
}))
hooks.POST("", handlePayment)
```

Defaults: HMAC-SHA256, hex signature, no timestamp, body up to 1MB (`MaxBodyBytes`, 413 above it). With a timestamp, the signed bytes are `timestamp + "." + body` and the timestamp (Unix seconds or milliseconds) must be within `Tolerance` (default 5 minutes) of now. Several `Secrets` let you rotate keys; `SecretFunc` picks secrets per request (per tenant or provider).

Providers differ, so every part is configurable: `Hash` (e.g. `sha1.New`, `sha512.New`), `Encoding` (`SignatureHex`, `SignatureBase64`, `SignatureBase64URL`), `Payload` for another signed format, `ParseTimestamp` for another time format, and `Extract` for providers that pack the timestamp and one or more signatures into one header:

```go
// Header like "t=1800000000,v1=<hex>,v1=<hex>"
Extract: func(c *context.Context) (string, []string, error) {
    ts, sigs := "", []string(nil)
    for _, part := range strings.Split(c.GetHeader("X-Provider-Signature"), ",") {
        k, v, _ := strings.Cut(part, "=")
        switch k {
        case "t":
            ts = v
        case "v1":
            sigs = append(sigs, v)
        }
    }
    return ts, sigs, nil
},
RequireTimestamp: true,
```

Failures answer 401 with `signature_missing`, `signature_invalid` or `signature_expired`. `ErrorHandler` receives an error that matches `ErrSignatureMissing`, `ErrSignatureInvalid`, `ErrSignatureExpired`, `ErrSignatureBodyTooLarge` or `ErrSignatureSecret` with `errors.Is`. Webhook routes usually also need to skip CSRF (`CSRFConfig.SkipPaths`).

### 6. Secure Headers
Protects your application from common web vulnerabilities by setting standard HTTP headers (HSTS, X-Frame-Options, CSP, etc.).

```go
app.Use(middleware.Secure())
```

#### Configuration
You can customize the security headers using `SecureWithConfig`:

```go
app.Use(middleware.SecureWithConfig(middleware.SecureConfig{
    XFrameOptions: "SAMEORIGIN",
    HSTSMaxAge:    31536000,
}))
```

HSTS is set only for TLS requests, or when `X-Forwarded-Proto: https` comes from a peer in `Engine.TrustedProxies` (spoofed headers from clients are ignored).

### 7. Max Body Size
Limit request body size to prevent large-payload attacks. Reads beyond the limit fail (e.g. in `Bind()`); handle the error and respond with 413 if desired.

```go
app.Use(middleware.MaxBodySize(1 << 20)) // 1MB
// or: middleware.MaxBodySizeBytes(10 * 1024 * 1024)
```

`kvolt.Default()` already includes a 1MB limit.

### 8. Request ID
Sets `X-Request-ID` on every response. Reuses a sanitized incoming header when present (alphanumeric / `.` / `_` / `-`, max 128); otherwise generates a UUID.

```go
app.Use(middleware.RequestID())
id, _ := c.Get(middleware.RequestIDKey)
```

### 9. Timeout
Puts a deadline on `c.Request.Context()`. Slow invoice/DB handlers should honor cancel.

```go
app.Use(middleware.Timeout(15 * time.Second))
```

When the deadline passes the client gets a `504` and the handler keeps running until it
returns. Go cannot stop a goroutine from outside, so a handler that ignores
`c.Request.Context()` keeps using CPU and connections; it just can no longer affect the
response. Pass the request context to database and HTTP calls so the work actually stops.

The handler runs on its own copy of the `Context`. If it finishes in time, the status and
any values it stored with `c.Set` are visible to the middleware outside `Timeout`. If it
does not, nothing it does afterwards reaches the response or the outer middleware.

### 10. JWT Authentication
```go
app.Use(middleware.JWT(middleware.JWTConfig{
    SigningKey:  os.Getenv("JWT_SECRET"), // required
    TokenLookup: "header:Authorization",
}))
```

### 11. Basic Auth / API Key / Health
```go
app.GET("/admin", middleware.BasicAuth(map[string]string{"a": "b"}), h)
app.GET("/api", middleware.APIKey("secret"), h)
app.GET("/livez", middleware.Live())
app.GET("/readyz", middleware.Ready(&readyFlag))
```

## Creating Custom Middleware

```go
// RequestTimer measures the duration of each request
func RequestTimer() func(c *kvolt.Context) error {
    return func(c *kvolt.Context) error {
        start := time.Now()
        
        // Process request
        c.Next()
        
        // Calculate duration and log
        latency := time.Since(start)
        log.Printf("[%s] %s | %v", c.Request.Method, c.Request.URL.Path, latency)
        
        // Optional: Add to response header
        c.Writer.Header().Set("X-Response-Time", latency.String())
        return nil
    }
}
```


