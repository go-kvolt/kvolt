package middleware

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-kvolt/kvolt/v2/context"
	"github.com/go-kvolt/kvolt/v2/pkg/httperr"
)

var sigNow = time.Unix(1_800_000_000, 0)

func macOf(h func() hash.Hash, secret, payload string) []byte {
	m := hmac.New(h, []byte(secret))
	m.Write([]byte(payload))
	return m.Sum(nil)
}

func hexSig(secret, payload string) string {
	return hex.EncodeToString(macOf(sha256.New, secret, payload))
}

// runSig runs mw on a POST with body and headers; the handler re-reads the body.
func runSig(t *testing.T, mw func(*context.Context) error, body string, headers map[string]string) (*httptest.ResponseRecorder, string, bool) {
	t.Helper()
	w := httptest.NewRecorder()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest("POST", "/hook", nil)
	} else {
		r = httptest.NewRequest("POST", "/hook", strings.NewReader(body))
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	c := context.New(w, r)
	hit := false
	got := ""
	c.Handlers = []context.HandlerFunc{func(c *context.Context) error {
		hit = true
		b, err := io.ReadAll(c.Request.Body)
		if err != nil {
			t.Fatalf("handler read: %v", err)
		}
		got = string(b)
		return c.String(200, "ok")
	}}
	if err := mw(c); err != nil {
		if he, ok := httperr.As(err); ok && !c.HeaderWritten() {
			w.Code = he.Status
		}
	}
	return w, got, hit
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	b := w.Body.String()
	i := strings.Index(b, `"error":"`)
	if i < 0 {
		return ""
	}
	rest := b[i+len(`"error":"`):]
	return rest[:strings.Index(rest, `"`)]
}

func TestVerifySignature_BodyOnly(t *testing.T) {
	mw := VerifySignature(SignatureConfig{Secrets: [][]byte{[]byte("s3cret")}})
	body := `{"event":"paid","amount":100}`

	w, got, hit := runSig(t, mw, body, map[string]string{"X-Signature": hexSig("s3cret", body)})
	if !hit || w.Code != 200 || got != body {
		t.Fatalf("valid: hit=%v code=%d body=%q", hit, w.Code, got)
	}
	// Upper-case hex is accepted.
	w, _, hit = runSig(t, mw, body, map[string]string{"X-Signature": strings.ToUpper(hexSig("s3cret", body))})
	if !hit || w.Code != 200 {
		t.Fatalf("upper hex: code=%d", w.Code)
	}
	// Wrong secret.
	w, _, hit = runSig(t, mw, body, map[string]string{"X-Signature": hexSig("other", body)})
	if hit || w.Code != 401 || errCode(t, w) != "signature_invalid" {
		t.Fatalf("wrong secret: code=%d body=%s", w.Code, w.Body.String())
	}
	// Tampered body.
	w, _, hit = runSig(t, mw, body+" ", map[string]string{"X-Signature": hexSig("s3cret", body)})
	if hit || w.Code != 401 {
		t.Fatalf("tampered: code=%d", w.Code)
	}
	// Missing header.
	w, _, hit = runSig(t, mw, body, nil)
	if hit || w.Code != 401 || errCode(t, w) != "signature_missing" {
		t.Fatalf("missing: code=%d body=%s", w.Code, w.Body.String())
	}
	// Not hex.
	w, _, hit = runSig(t, mw, body, map[string]string{"X-Signature": "zz-not-hex"})
	if hit || w.Code != 401 || errCode(t, w) != "signature_invalid" {
		t.Fatalf("bad hex: code=%d", w.Code)
	}
}

func TestVerifySignature_EmptyBody(t *testing.T) {
	mw := VerifySignature(SignatureConfig{Secrets: [][]byte{[]byte("k")}})
	w, _, hit := runSig(t, mw, "", map[string]string{"X-Signature": hexSig("k", "")})
	if !hit || w.Code != 200 {
		t.Fatalf("code=%d", w.Code)
	}
}

func TestVerifySignature_PrefixAndHeader(t *testing.T) {
	mw := VerifySignature(SignatureConfig{
		Secrets: [][]byte{[]byte("k")},
		Header:  "X-Hub-Signature-256",
		Prefix:  "sha256=",
	})
	body := "payload"
	w, _, hit := runSig(t, mw, body, map[string]string{"X-Hub-Signature-256": "SHA256=" + hexSig("k", body)})
	if !hit || w.Code != 200 {
		t.Fatalf("with prefix: code=%d", w.Code)
	}
	w, _, hit = runSig(t, mw, body, map[string]string{"X-Hub-Signature-256": hexSig("k", body)})
	if hit || w.Code != 401 {
		t.Fatalf("without prefix: code=%d", w.Code)
	}
	w, _, hit = runSig(t, mw, body, map[string]string{"X-Hub-Signature-256": "sha"})
	if hit || w.Code != 401 {
		t.Fatalf("short value: code=%d", w.Code)
	}
}

func TestVerifySignature_Base64AndHash(t *testing.T) {
	body := "hello"
	raw := macOf(sha1.New, "k", body)
	cases := []struct {
		enc SignatureEncoding
		sig string
	}{
		{SignatureBase64, base64.StdEncoding.EncodeToString(raw)},
		{SignatureBase64, base64.RawStdEncoding.EncodeToString(raw)},
		{SignatureBase64URL, base64.URLEncoding.EncodeToString(raw)},
		{SignatureBase64URL, base64.RawURLEncoding.EncodeToString(raw)},
	}
	for i, tc := range cases {
		mw := VerifySignature(SignatureConfig{Secrets: [][]byte{[]byte("k")}, Encoding: tc.enc, Hash: sha1.New})
		w, _, hit := runSig(t, mw, body, map[string]string{"X-Signature": tc.sig})
		if !hit || w.Code != 200 {
			t.Fatalf("case %d: code=%d", i, w.Code)
		}
	}
	mw := VerifySignature(SignatureConfig{Secrets: [][]byte{[]byte("k")}, Encoding: SignatureBase64})
	w, _, hit := runSig(t, mw, body, map[string]string{"X-Signature": "***"})
	if hit || w.Code != 401 {
		t.Fatalf("bad base64: code=%d", w.Code)
	}
}

func TestVerifySignature_SecretRotation(t *testing.T) {
	mw := VerifySignature(SignatureConfig{Secrets: [][]byte{[]byte("new"), []byte("old")}})
	for _, s := range []string{"new", "old"} {
		w, _, hit := runSig(t, mw, "b", map[string]string{"X-Signature": hexSig(s, "b")})
		if !hit || w.Code != 200 {
			t.Fatalf("secret %s: code=%d", s, w.Code)
		}
	}
}

func TestVerifySignature_Timestamp(t *testing.T) {
	mw := VerifySignature(SignatureConfig{
		Secrets:         [][]byte{[]byte("k")},
		TimestampHeader: "X-Timestamp",
		Now:             func() time.Time { return sigNow },
	})
	body := `{"a":1}`
	sign := func(ts string) map[string]string {
		return map[string]string{"X-Signature": hexSig("k", ts+"."+body), "X-Timestamp": ts}
	}
	sec := func(d time.Duration) string { return strconv.FormatInt(sigNow.Add(d).Unix(), 10) }

	if w, _, hit := runSig(t, mw, body, sign(sec(0))); !hit || w.Code != 200 {
		t.Fatalf("fresh: code=%d", w.Code)
	}
	if w, _, hit := runSig(t, mw, body, sign(sec(-4*time.Minute))); !hit || w.Code != 200 {
		t.Fatalf("within tolerance: code=%d", w.Code)
	}
	// Milliseconds are read as milliseconds.
	ms := strconv.FormatInt(sigNow.UnixMilli(), 10)
	if w, _, hit := runSig(t, mw, body, sign(ms)); !hit || w.Code != 200 {
		t.Fatalf("millis: code=%d", w.Code)
	}
	// Replay of an old request.
	w, _, hit := runSig(t, mw, body, sign(sec(-10*time.Minute)))
	if hit || w.Code != 401 || errCode(t, w) != "signature_expired" {
		t.Fatalf("old: code=%d body=%s", w.Code, w.Body.String())
	}
	// Too far ahead.
	if w, _, hit := runSig(t, mw, body, sign(sec(10*time.Minute))); hit || w.Code != 401 {
		t.Fatalf("future: code=%d", w.Code)
	}
	// Timestamp is part of the signature: changing it breaks the signature.
	h := sign(sec(0))
	h["X-Timestamp"] = sec(time.Second)
	if w, _, hit := runSig(t, mw, body, h); hit || w.Code != 401 {
		t.Fatalf("changed timestamp: code=%d", w.Code)
	}
	// Required.
	w, _, hit = runSig(t, mw, body, map[string]string{"X-Signature": hexSig("k", body)})
	if hit || w.Code != 401 || errCode(t, w) != "signature_missing" {
		t.Fatalf("no timestamp: code=%d", w.Code)
	}
	// Not a number, or not positive.
	for _, bad := range []string{"yesterday", "-5", "0"} {
		if w, _, hit := runSig(t, mw, body, sign(bad)); hit || w.Code != 401 {
			t.Fatalf("bad timestamp %q: code=%d", bad, w.Code)
		}
	}
}

func TestVerifySignature_CustomToleranceParserPayload(t *testing.T) {
	mw := VerifySignature(SignatureConfig{
		Secrets:         [][]byte{[]byte("k")},
		TimestampHeader: "X-Ts",
		Tolerance:       30 * time.Second,
		ParseTimestamp:  func(s string) (time.Time, error) { return time.Parse(time.RFC3339, s) },
		Payload: func(ts string, body []byte) []byte {
			return []byte("v0:" + ts + ":" + string(body))
		},
		Now: func() time.Time { return sigNow },
	})
	ts := sigNow.Add(-20 * time.Second).UTC().Format(time.RFC3339)
	h := map[string]string{"X-Ts": ts, "X-Signature": hexSig("k", "v0:"+ts+":b")}
	if w, _, hit := runSig(t, mw, "b", h); !hit || w.Code != 200 {
		t.Fatalf("custom: code=%d", w.Code)
	}
	ts = sigNow.Add(-40 * time.Second).UTC().Format(time.RFC3339)
	h = map[string]string{"X-Ts": ts, "X-Signature": hexSig("k", "v0:"+ts+":b")}
	if w, _, hit := runSig(t, mw, "b", h); hit || w.Code != 401 {
		t.Fatalf("outside custom tolerance: code=%d", w.Code)
	}
}

// stripeLike parses "t=<ts>,v1=<sig>,v1=<sig>".
func stripeLike(c *context.Context) (string, []string, error) {
	h := c.Request.Header.Get("X-Provider-Signature")
	if h == "" {
		return "", nil, nil
	}
	ts := ""
	var sigs []string
	for _, part := range strings.Split(h, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return "", nil, errors.New("malformed signature header")
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			sigs = append(sigs, v)
		}
	}
	return ts, sigs, nil
}

func TestVerifySignature_Extract(t *testing.T) {
	mw := VerifySignature(SignatureConfig{
		Secrets:          [][]byte{[]byte("k")},
		Extract:          stripeLike,
		RequireTimestamp: true,
		Now:              func() time.Time { return sigNow },
	})
	body := "evt"
	ts := strconv.FormatInt(sigNow.Unix(), 10)
	good := hexSig("k", ts+"."+body)

	h := map[string]string{"X-Provider-Signature": "t=" + ts + ",v1=deadbeef,v1=" + good}
	if w, _, hit := runSig(t, mw, body, h); !hit || w.Code != 200 {
		t.Fatalf("second signature matches: code=%d", w.Code)
	}
	h = map[string]string{"X-Provider-Signature": "t=" + ts + ",v1=deadbeef"}
	if w, _, hit := runSig(t, mw, body, h); hit || w.Code != 401 {
		t.Fatalf("no match: code=%d", w.Code)
	}
	h = map[string]string{"X-Provider-Signature": "v1=" + good}
	if w, _, hit := runSig(t, mw, body, h); hit || w.Code != 401 {
		t.Fatalf("no timestamp: code=%d", w.Code)
	}
	h = map[string]string{"X-Provider-Signature": "garbage"}
	if w, _, hit := runSig(t, mw, body, h); hit || w.Code != 401 {
		t.Fatalf("extract error: code=%d", w.Code)
	}
	if w, _, hit := runSig(t, mw, body, nil); hit || w.Code != 401 || errCode(t, w) != "signature_missing" {
		t.Fatalf("no header: code=%d", w.Code)
	}
}

func TestVerifySignature_BodyLimit(t *testing.T) {
	mw := VerifySignature(SignatureConfig{Secrets: [][]byte{[]byte("k")}, MaxBodyBytes: 8})
	body := "123456789"
	w, _, hit := runSig(t, mw, body, map[string]string{"X-Signature": hexSig("k", body)})
	if hit || w.Code != 413 {
		t.Fatalf("over limit: code=%d", w.Code)
	}
	body = "12345678"
	if w, _, hit := runSig(t, mw, body, map[string]string{"X-Signature": hexSig("k", body)}); !hit || w.Code != 200 {
		t.Fatalf("at limit: code=%d", w.Code)
	}
	// No limit.
	mw = VerifySignature(SignatureConfig{Secrets: [][]byte{[]byte("k")}, MaxBodyBytes: -1})
	body = strings.Repeat("x", 2<<20)
	if w, _, hit := runSig(t, mw, body, map[string]string{"X-Signature": hexSig("k", body)}); !hit || w.Code != 200 {
		t.Fatalf("unlimited: code=%d", w.Code)
	}
}

func TestVerifySignature_MaxBytesReaderBefore(t *testing.T) {
	sig := VerifySignature(SignatureConfig{Secrets: [][]byte{[]byte("k")}})
	body := "0123456789"
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.Header.Set("X-Signature", hexSig("k", body))
	c := context.New(w, r)
	c.Handlers = []context.HandlerFunc{sig, func(c *context.Context) error { return c.String(200, "ok") }}
	_ = MaxBodySize(4)(c)
	if w.Code != 413 {
		t.Fatalf("code=%d", w.Code)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestVerifySignature_ReadError(t *testing.T) {
	mw := VerifySignature(SignatureConfig{Secrets: [][]byte{[]byte("k")}})
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", io.NopCloser(errReader{}))
	r.Header.Set("X-Signature", hexSig("k", ""))
	c := context.New(w, r)
	c.Handlers = []context.HandlerFunc{func(c *context.Context) error { t.Fatal("handler ran"); return nil }}
	_ = mw(c)
	if w.Code != 401 {
		t.Fatalf("code=%d", w.Code)
	}
}

func TestVerifySignature_SecretFunc(t *testing.T) {
	secrets := map[string]string{"acme": "acme-key"}
	mw := VerifySignature(SignatureConfig{
		SecretFunc: func(c *context.Context) ([][]byte, error) {
			tenant := c.Request.Header.Get("X-Tenant")
			if tenant == "broken" {
				return nil, errors.New("vault down")
			}
			if tenant == "panic" {
				panic("boom")
			}
			if s, ok := secrets[tenant]; ok {
				return [][]byte{[]byte(s)}, nil
			}
			return nil, nil
		},
	})
	body := "x"
	ok := map[string]string{"X-Tenant": "acme", "X-Signature": hexSig("acme-key", body)}
	if w, _, hit := runSig(t, mw, body, ok); !hit || w.Code != 200 {
		t.Fatalf("acme: code=%d", w.Code)
	}
	for _, tenant := range []string{"broken", "panic", "unknown"} {
		h := map[string]string{"X-Tenant": tenant, "X-Signature": hexSig("acme-key", body)}
		if w, _, hit := runSig(t, mw, body, h); hit || w.Code != 500 {
			t.Fatalf("%s: code=%d", tenant, w.Code)
		}
	}
}

func TestVerifySignature_ErrorHandler(t *testing.T) {
	var seen error
	mw := VerifySignature(SignatureConfig{
		Secrets: [][]byte{[]byte("k")},
		ErrorHandler: func(c *context.Context, err error) error {
			seen = err
			return httperr.New(http.StatusForbidden, "bad_hook", "nope")
		},
	})
	w, _, hit := runSig(t, mw, "b", map[string]string{"X-Signature": "00"})
	if hit || w.Code != 403 || !errors.Is(seen, ErrSignatureInvalid) {
		t.Fatalf("code=%d seen=%v", w.Code, seen)
	}

	// A panicking handler falls back to the default response.
	mw = VerifySignature(SignatureConfig{
		Secrets:      [][]byte{[]byte("k")},
		ErrorHandler: func(c *context.Context, err error) error { panic("oops") },
	})
	if w, _, hit := runSig(t, mw, "b", nil); hit || w.Code != 401 {
		t.Fatalf("panic handler: code=%d", w.Code)
	}

	// Returning nil stops the request without writing more.
	mw = VerifySignature(SignatureConfig{
		Secrets: [][]byte{[]byte("k")},
		ErrorHandler: func(c *context.Context, err error) error {
			return c.String(http.StatusTeapot, "custom")
		},
	})
	if w, _, hit := runSig(t, mw, "b", nil); hit || w.Code != http.StatusTeapot {
		t.Fatalf("custom write: code=%d", w.Code)
	}
}

func TestVerifySignature_PanicInExtract(t *testing.T) {
	mw := VerifySignature(SignatureConfig{
		Secrets: [][]byte{[]byte("k")},
		Extract: func(c *context.Context) (string, []string, error) { panic("bad parser") },
	})
	if w, _, hit := runSig(t, mw, "b", nil); hit || w.Code != 401 {
		t.Fatalf("code=%d", w.Code)
	}
}

func TestVerifySignature_NilContextAndRequest(t *testing.T) {
	mw := VerifySignature(SignatureConfig{Secrets: [][]byte{[]byte("k")}})
	if err := mw(nil); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c := context.New(w, nil)
	_ = mw(c)
	if w.Code != 401 {
		t.Fatalf("nil request: code=%d", w.Code)
	}
}

func TestVerifySignature_ConfigPanics(t *testing.T) {
	for name, cfg := range map[string]SignatureConfig{
		"no secret":    {},
		"empty secret": {Secrets: [][]byte{[]byte("ok"), {}}},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("%s: expected panic", name)
				}
			}()
			VerifySignature(cfg)
		}()
	}
}

func TestVerifySignature_EmptySecretFromFuncSkipped(t *testing.T) {
	mw := VerifySignature(SignatureConfig{
		SecretFunc: func(*context.Context) ([][]byte, error) { return [][]byte{{}, []byte("k")}, nil },
	})
	if w, _, hit := runSig(t, mw, "b", map[string]string{"X-Signature": hexSig("k", "b")}); !hit || w.Code != 200 {
		t.Fatalf("code=%d", w.Code)
	}
}

func TestLimitedBody(t *testing.T) {
	l := &limitedBody{rc: io.NopCloser(strings.NewReader("abcdef")), left: 3}
	b, err := io.ReadAll(l)
	if !errors.Is(err, ErrSignatureBodyTooLarge) || len(b) != 4 {
		t.Fatalf("b=%q err=%v", b, err)
	}
	if n, err := l.Read(make([]byte, 1)); n != 0 || !errors.Is(err, ErrSignatureBodyTooLarge) {
		t.Fatalf("after limit n=%d err=%v", n, err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}
