package kvolt

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-kvolt/kvolt/v2/context"
	"github.com/go-kvolt/kvolt/v2/middleware"
)

func TestRoute_RequirePermissionFromParam(t *testing.T) {
	app := New()
	check := func(c *context.Context, perm string) (bool, error) {
		return perm == "records.invoice.read", nil
	}
	g := app.Group("/records")
	g.Use(middleware.RequirePermissionFrom(func(c *context.Context) (string, error) {
		return "records." + c.Param("type") + ".read", nil
	}, check))
	g.GET("/:type", func(c *context.Context) error { return c.String(200, c.Param("type")) })

	for path, want := range map[string]int{"/records/invoice": 200, "/records/payroll": 403} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Fatalf("%s: want %d got %d (%s)", path, want, w.Code, w.Body.String())
		}
	}
}

func TestRoute_VerifySignatureThenBind(t *testing.T) {
	app := New()
	now := time.Now()
	hooks := app.Group("/hooks")
	hooks.Use(middleware.VerifySignature(middleware.SignatureConfig{
		Secrets:         [][]byte{[]byte("whsec")},
		Header:          "X-Hook-Signature",
		Prefix:          "sha256=",
		TimestampHeader: "X-Hook-Timestamp",
	}))
	hooks.POST("/pay", func(c *context.Context) error {
		var in struct {
			ID string `json:"id"`
		}
		if err := c.BindJSON(&in); err != nil {
			return err
		}
		return c.String(200, in.ID)
	})

	body := `{"id":"pay_1"}`
	ts := strconv.FormatInt(now.Unix(), 10)
	m := hmac.New(sha256.New, []byte("whsec"))
	m.Write([]byte(ts + "." + body))
	sig := "sha256=" + hex.EncodeToString(m.Sum(nil))

	send := func(sig, ts string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/hooks/pay", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Hook-Signature", sig)
		r.Header.Set("X-Hook-Timestamp", ts)
		app.ServeHTTP(w, r)
		return w
	}
	if w := send(sig, ts); w.Code != 200 || w.Body.String() != "pay_1" {
		t.Fatalf("valid: code=%d body=%s", w.Code, w.Body.String())
	}
	if w := send("sha256=00", ts); w.Code != 401 {
		t.Fatalf("invalid: code=%d", w.Code)
	}
}
