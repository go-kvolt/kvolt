package middleware

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-kvolt/kvolt/v2/context"
	"github.com/go-kvolt/kvolt/v2/pkg/httperr"
)

// SignatureEncoding says how the signature in the request is written.
type SignatureEncoding int

const (
	// SignatureHex is lower- or upper-case hexadecimal (default).
	SignatureHex SignatureEncoding = iota
	// SignatureBase64 is standard base64, with or without padding.
	SignatureBase64
	// SignatureBase64URL is URL-safe base64, with or without padding.
	SignatureBase64URL
)

const (
	// DefaultSignatureHeader is used when SignatureConfig.Header is empty.
	DefaultSignatureHeader = "X-Signature"
	// DefaultSignatureTolerance is the accepted clock difference for a signed timestamp.
	DefaultSignatureTolerance = 5 * time.Minute
	// DefaultSignatureMaxBodyBytes caps the body read for verification (1MB).
	DefaultSignatureMaxBodyBytes = 1 << 20
)

// Errors passed to SignatureConfig.ErrorHandler. Match them with errors.Is.
var (
	// ErrSignatureMissing: no signature (or no required timestamp) in the request.
	ErrSignatureMissing = errors.New("signature missing")
	// ErrSignatureInvalid: the signature does not match any secret, or cannot be decoded.
	ErrSignatureInvalid = errors.New("signature invalid")
	// ErrSignatureExpired: the signed timestamp is outside the tolerance (possible replay).
	ErrSignatureExpired = errors.New("signature timestamp outside tolerance")
	// ErrSignatureBodyTooLarge: the body is larger than MaxBodyBytes.
	ErrSignatureBodyTooLarge = errors.New("signed body too large")
	// ErrSignatureSecret: SecretFunc failed or returned no secret.
	ErrSignatureSecret = errors.New("signature secret unavailable")
)

// SignatureConfig configures VerifySignature. The defaults verify a hex HMAC-SHA256
// of the raw body in the X-Signature header, with no timestamp.
type SignatureConfig struct {
	// Secrets are the shared secrets. A signature made with any of them passes,
	// so a new secret can be added before the old one is removed.
	// Required unless SecretFunc is set.
	Secrets [][]byte
	// SecretFunc returns the secrets for this request (for example per tenant or
	// per provider). It overrides Secrets. An error or an empty list answers 500.
	SecretFunc func(c *context.Context) ([][]byte, error)

	// Header holds the signature (default X-Signature). Ignored when Extract is set.
	Header string
	// Prefix is removed from the header value before decoding, for example "sha256=".
	// When set, a value without it is rejected. Matched case-insensitively.
	Prefix string
	// Encoding of the signature (default SignatureHex).
	Encoding SignatureEncoding
	// Hash builds the HMAC hash (default sha256.New).
	Hash func() hash.Hash

	// TimestampHeader holds the time the sender signed the request. When set, the
	// timestamp is required, must be within Tolerance of now, and is signed with the
	// body (see Payload). Ignored when Extract is set.
	TimestampHeader string
	// RequireTimestamp rejects requests without a timestamp when Extract is used.
	// It is implied by TimestampHeader.
	RequireTimestamp bool
	// Tolerance is the accepted difference between the signed timestamp and now,
	// in either direction (default 5 minutes).
	Tolerance time.Duration
	// ParseTimestamp reads the timestamp. The default accepts Unix seconds, or
	// Unix milliseconds for values of 13 digits or more.
	ParseTimestamp func(timestamp string) (time.Time, error)

	// Payload builds the signed bytes. The default is the raw body, or
	// timestamp + "." + body when a timestamp is present.
	Payload func(timestamp string, body []byte) []byte
	// Extract reads the timestamp and the candidate signatures from the request,
	// for providers that pack them into one header (for example "t=...,v1=...").
	// It overrides Header, Prefix and TimestampHeader. Returned signatures are
	// still decoded with Encoding.
	Extract func(c *context.Context) (timestamp string, signatures []string, err error)

	// MaxBodyBytes caps the body read for verification (default 1MB; negative for
	// no limit). Larger bodies answer 413.
	MaxBodyBytes int64
	// Now returns the current time (default time.Now). Useful in tests.
	Now func() time.Time
	// ErrorHandler writes the response for a failed check. err wraps one of the
	// ErrSignature* errors. The default answers 401 (413 for a large body, 500 for a
	// secret failure) with an httperr JSON body. Return nil when the handler wrote
	// the response itself; the request stops either way.
	ErrorHandler func(c *context.Context, err error) error
}

// VerifySignature checks that a request (typically a webhook or callback) was signed
// with a shared secret, using an HMAC over the raw body and an optional timestamp.
// Signatures are compared in constant time. The body is restored afterwards, so
// handlers can still call Bind or RawBody.
//
//	hooks := app.Group("/hooks/payments")
//	hooks.Use(middleware.VerifySignature(middleware.SignatureConfig{
//	    Secrets:         [][]byte{[]byte(os.Getenv("PAYMENTS_WEBHOOK_SECRET"))},
//	    Header:          "X-Payments-Signature",
//	    TimestampHeader: "X-Payments-Timestamp",
//	}))
//	hooks.POST("", handler)
func VerifySignature(cfg SignatureConfig) func(c *context.Context) error {
	if cfg.SecretFunc == nil {
		if len(cfg.Secrets) == 0 {
			panic("middleware: SignatureConfig needs Secrets or SecretFunc")
		}
		for _, s := range cfg.Secrets {
			if len(s) == 0 {
				panic("middleware: SignatureConfig has an empty secret")
			}
		}
		secrets := cfg.Secrets
		cfg.SecretFunc = func(*context.Context) ([][]byte, error) { return secrets, nil }
	}
	if cfg.Header == "" {
		cfg.Header = DefaultSignatureHeader
	}
	if cfg.Hash == nil {
		cfg.Hash = sha256.New
	}
	if cfg.TimestampHeader != "" {
		cfg.RequireTimestamp = true
	}
	if cfg.Tolerance <= 0 {
		cfg.Tolerance = DefaultSignatureTolerance
	}
	if cfg.ParseTimestamp == nil {
		cfg.ParseTimestamp = parseUnixTimestamp
	}
	if cfg.Payload == nil {
		cfg.Payload = defaultSignaturePayload
	}
	if cfg.MaxBodyBytes == 0 {
		cfg.MaxBodyBytes = DefaultSignatureMaxBodyBytes
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.ErrorHandler == nil {
		cfg.ErrorHandler = defaultSignatureErrorHandler
	}

	return func(c *context.Context) error {
		if c == nil {
			return nil
		}
		if err := verifySignature(c, &cfg); err != nil {
			var res error
			func() {
				defer func() {
					if r := recover(); r != nil {
						res = defaultSignatureErrorHandler(c, err)
					}
				}()
				res = cfg.ErrorHandler(c, err)
			}()
			return writeMiddlewareError(c, res)
		}
		c.Next()
		return nil
	}
}

func verifySignature(c *context.Context, cfg *SignatureConfig) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: panic: %v", ErrSignatureInvalid, r)
		}
	}()
	if c.Request == nil {
		return ErrSignatureMissing
	}

	timestamp, signatures, err := extractSignature(c, cfg)
	if err != nil {
		return err
	}
	if len(signatures) == 0 {
		return ErrSignatureMissing
	}
	if timestamp == "" && cfg.RequireTimestamp {
		return fmt.Errorf("%w: timestamp", ErrSignatureMissing)
	}
	if timestamp != "" {
		ts, perr := cfg.ParseTimestamp(timestamp)
		if perr != nil {
			return fmt.Errorf("%w: bad timestamp", ErrSignatureInvalid)
		}
		diff := cfg.Now().Sub(ts)
		if diff < 0 {
			diff = -diff
		}
		if diff > cfg.Tolerance {
			return ErrSignatureExpired
		}
	}

	decoded := make([][]byte, 0, len(signatures))
	for _, s := range signatures {
		if b, ok := decodeSignature(strings.TrimSpace(s), cfg.Encoding); ok {
			decoded = append(decoded, b)
		}
	}
	if len(decoded) == 0 {
		return ErrSignatureInvalid
	}

	body, err := readSignedBody(c, cfg.MaxBodyBytes)
	if err != nil {
		return err
	}

	var secrets [][]byte
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("panic: %v", r)
			}
		}()
		secrets, err = cfg.SecretFunc(c)
	}()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrSignatureSecret, err)
	}
	payload := cfg.Payload(timestamp, body)
	matched := false
	usable := 0
	for _, secret := range secrets {
		if len(secret) == 0 {
			continue
		}
		usable++
		mac := hmac.New(cfg.Hash, secret)
		_, _ = mac.Write(payload)
		expected := mac.Sum(nil)
		for _, got := range decoded {
			// Check every pair so the time taken does not depend on which one matched.
			if hmac.Equal(expected, got) {
				matched = true
			}
		}
	}
	if usable == 0 {
		return ErrSignatureSecret
	}
	if !matched {
		return ErrSignatureInvalid
	}
	return nil
}

func extractSignature(c *context.Context, cfg *SignatureConfig) (string, []string, error) {
	if cfg.Extract != nil {
		ts, sigs, err := cfg.Extract(c)
		if err != nil {
			return "", nil, fmt.Errorf("%w: %v", ErrSignatureInvalid, err)
		}
		return strings.TrimSpace(ts), sigs, nil
	}
	raw := strings.TrimSpace(c.Request.Header.Get(cfg.Header))
	if raw == "" {
		return "", nil, ErrSignatureMissing
	}
	if cfg.Prefix != "" {
		if len(raw) < len(cfg.Prefix) || !strings.EqualFold(raw[:len(cfg.Prefix)], cfg.Prefix) {
			return "", nil, ErrSignatureInvalid
		}
		raw = raw[len(cfg.Prefix):]
	}
	ts := ""
	if cfg.TimestampHeader != "" {
		ts = strings.TrimSpace(c.Request.Header.Get(cfg.TimestampHeader))
	}
	return ts, []string{raw}, nil
}

func decodeSignature(s string, enc SignatureEncoding) ([]byte, bool) {
	if s == "" {
		return nil, false
	}
	var (
		b   []byte
		err error
	)
	switch enc {
	case SignatureBase64:
		b, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
	case SignatureBase64URL:
		b, err = base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	default:
		b, err = hex.DecodeString(s)
	}
	if err != nil || len(b) == 0 {
		return nil, false
	}
	return b, true
}

// readSignedBody reads the whole body (at most max bytes when max > 0) through
// Context.RawBody, which restores Request.Body for the handler.
func readSignedBody(c *context.Context, max int64) ([]byte, error) {
	if c.Request.Body == nil || c.Request.Body == http.NoBody {
		return []byte{}, nil
	}
	if max > 0 {
		c.Request.Body = &limitedBody{rc: c.Request.Body, left: max}
	}
	b, err := c.RawBody()
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.Is(err, ErrSignatureBodyTooLarge) || errors.As(err, &mbe) {
			return nil, ErrSignatureBodyTooLarge
		}
		if errors.Is(err, io.EOF) {
			return []byte{}, nil
		}
		return nil, fmt.Errorf("%w: read body: %v", ErrSignatureInvalid, err)
	}
	return b, nil
}

// limitedBody fails with ErrSignatureBodyTooLarge once more than left bytes are read.
type limitedBody struct {
	rc   io.ReadCloser
	left int64
}

func (l *limitedBody) Read(p []byte) (int, error) {
	if l.left < 0 {
		return 0, ErrSignatureBodyTooLarge
	}
	if int64(len(p)) > l.left+1 {
		p = p[:l.left+1]
	}
	n, err := l.rc.Read(p)
	l.left -= int64(n)
	if l.left < 0 {
		return n, ErrSignatureBodyTooLarge
	}
	return n, err
}

func (l *limitedBody) Close() error { return l.rc.Close() }

func parseUnixTimestamp(s string) (time.Time, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	if n <= 0 {
		return time.Time{}, fmt.Errorf("timestamp must be positive")
	}
	if n >= 1e12 {
		return time.UnixMilli(n), nil
	}
	return time.Unix(n, 0), nil
}

func defaultSignaturePayload(timestamp string, body []byte) []byte {
	if timestamp == "" {
		return body
	}
	out := make([]byte, 0, len(timestamp)+1+len(body))
	out = append(out, timestamp...)
	out = append(out, '.')
	return append(out, body...)
}

func defaultSignatureErrorHandler(_ *context.Context, err error) error {
	switch {
	case errors.Is(err, ErrSignatureBodyTooLarge):
		return httperr.New(http.StatusRequestEntityTooLarge, "payload_too_large", "request body is too large")
	case errors.Is(err, ErrSignatureSecret):
		return httperr.Internal("signature check failed")
	case errors.Is(err, ErrSignatureExpired):
		return httperr.Unauthorized("signature_expired", "signature timestamp is too old or too far ahead")
	case errors.Is(err, ErrSignatureMissing):
		return httperr.Unauthorized("signature_missing", "request signature is missing")
	default:
		return httperr.Unauthorized("signature_invalid", "request signature is invalid")
	}
}
