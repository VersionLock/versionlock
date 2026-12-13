package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/VersionLock/versionlock/internal/contracttest"
)

var token = "vls_" + strings.Repeat("A", 43)

func TestErrorCodesMatchTheContract(t *testing.T) {
	var fx struct {
		Codes []struct {
			Code   string `json:"code"`
			Status int    `json:"status"`
		} `json:"codes"`
	}
	contracttest.Decode(t, "error-codes.v1.json", &fx)
	if len(fx.Codes) != len(Codes) {
		t.Errorf("the contract has %d codes, the client %d", len(fx.Codes), len(Codes))
	}
	for _, c := range fx.Codes {
		if Codes[c.Code] != c.Status {
			t.Errorf("%s: client says %d, contract %d", c.Code, Codes[c.Code], c.Status)
		}
	}
}

func TestTheContractsTokenIsValid(t *testing.T) {
	if !ValidToken(token) || ValidToken("vls_short") || ValidToken("abc_"+strings.Repeat("A", 43)) {
		t.Fatal("ValidToken")
	}
}

func client(t *testing.T, srv *httptest.Server) (*Client, *[]time.Duration) {
	t.Helper()
	c, err := New(srv.URL+"/api/v1/", token, "versionlock-cli/test")
	if err != nil {
		t.Fatal(err)
	}
	var slept []time.Duration
	c.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	return c, &slept
}

func TestPushSendsGzippedJSONWithTheToken(t *testing.T) {
	accepted := contracttest.Read(t, "snapshot-accepted.v1.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/snapshots" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		for h, want := range map[string]string{
			"Authorization":    "Bearer " + token,
			"Content-Type":     "application/json",
			"Content-Encoding": "gzip",
			"User-Agent":       "versionlock-cli/test",
		} {
			if got := r.Header.Get(h); got != want {
				t.Errorf("%s = %q, want %q", h, got, want)
			}
		}
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(zr)
		if string(body) != `{"contract":1}` {
			t.Errorf("body %s", body)
		}
		w.WriteHeader(http.StatusAccepted)
		w.Write(accepted)
	}))
	defer srv.Close()
	c, _ := client(t, srv)
	a, err := c.Push(context.Background(), []byte(`{"contract":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if a.SnapshotID != "5b0f8d3e-6a7c-4c1e-9f2a-0d4b8e7c6a51" || a.Status != StatusQueued {
		t.Fatalf("%+v", a)
	}
}

func TestRetryableAnswersAreRetriedAndOthersAreNot(t *testing.T) {
	accepted := contracttest.Read(t, "snapshot-accepted.v1.json")
	answers := []func(w http.ResponseWriter){
		func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(429)
			w.Write([]byte(`{"error":{"code":"rate_limited","message":"slow down"}}`))
		},
		func(w http.ResponseWriter) { w.WriteHeader(503) },
		func(w http.ResponseWriter) { w.WriteHeader(202); w.Write(accepted) },
		func(w http.ResponseWriter) {
			w.WriteHeader(422)
			w.Write([]byte(`{"error":{"code":"invalid_field","message":"scope must be deployed or repository","field":"scope"}}`))
		},
	}
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answers[calls](w)
		calls++
	}))
	defer srv.Close()
	c, slept := client(t, srv)
	if _, err := c.Push(context.Background(), []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || len(*slept) != 2 || (*slept)[0] != 3*time.Second || (*slept)[1] != 4*time.Second {
		t.Fatalf("calls %d, slept %v", calls, *slept)
	}
	_, err := c.Push(context.Background(), []byte(`{}`))
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeInvalidField || e.Field != "scope" || e.Retryable() || calls != 4 {
		t.Fatalf("err %v, calls %d", err, calls)
	}
}

func TestAttemptsRunOut(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(500)
	}))
	defer srv.Close()
	c, _ := client(t, srv)
	_, err := c.Push(context.Background(), []byte(`{}`))
	var e *Error
	if !errors.As(err, &e) || e.Status != 500 || calls != 4 {
		t.Fatalf("err %v, calls %d", err, calls)
	}
}

func TestARedirectIsNotFollowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/snapshots" {
			t.Errorf("followed to %s", r.URL.Path)
		}
		http.Redirect(w, r, "https://elsewhere.example/api/v1/snapshots", http.StatusMovedPermanently)
	}))
	defer srv.Close()
	c, _ := client(t, srv)
	_, err := c.Push(context.Background(), []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "redirects to https://elsewhere.example") {
		t.Fatalf("err %v", err)
	}
}

func TestStatusFixturesDecode(t *testing.T) {
	for name, want := range map[string]string{
		"snapshot-status-queued.v1.json": StatusQueued,
		"snapshot-status-done.v1.json":   StatusDone,
		"snapshot-status-failed.v1.json": StatusFailed,
	} {
		body := contracttest.Read(t, name)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/snapshots/5b0f8d3e-6a7c-4c1e-9f2a-0d4b8e7c6a51" {
				t.Errorf("%s %s", r.Method, r.URL.Path)
			}
			w.Write(body)
		}))
		c, _ := client(t, srv)
		s, raw, err := c.Status(context.Background(), "5b0f8d3e-6a7c-4c1e-9f2a-0d4b8e7c6a51")
		srv.Close()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s.Status != want || !bytes.Equal(raw, body) {
			t.Errorf("%s: status %q", name, s.Status)
		}
		switch want {
		case StatusDone:
			if s.Result == nil || s.Result.Findings.High != 1 || len(s.Result.Top) != 1 || s.Result.Top[0].Name != "drupal/webform" {
				t.Errorf("result %+v", s.Result)
			}
		case StatusFailed:
			if s.Failure == nil || s.Failure.Code != "gave_up" {
				t.Errorf("failure %+v", s.Failure)
			}
		}
		if s.Finished() != (want != StatusQueued) {
			t.Errorf("%s: finished %v", name, s.Finished())
		}
	}
}

func TestAnotherContractIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"contract":2,"status":"done"}`))
	}))
	defer srv.Close()
	c, _ := client(t, srv)
	_, _, err := c.Status(context.Background(), "5b0f8d3e-6a7c-4c1e-9f2a-0d4b8e7c6a51")
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeUnsupportedContract {
		t.Fatalf("err %v", err)
	}
}

func TestAStatusIDIsChecked(t *testing.T) {
	c, err := New("https://versionlock.example/api/v1", token, "t")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Status(context.Background(), "../../admin"); err == nil {
		t.Fatal("a path was accepted as an id")
	}
}

func TestTheTokenTravelsOnlyOverTLS(t *testing.T) {
	for base, ok := range map[string]bool{
		"https://versionlock.com/api/v1":         true,
		"http://localhost:8080/api/v1":           true,
		"http://127.0.0.1/api/v1":                true,
		"http://versionlock.com/api/v1":          false,
		"https://user:pass@versionlock.com/api":  false,
		"https://versionlock.com/api/v1?debug=1": false,
		"versionlock.com":                        false,
	} {
		if _, err := New(base, token, "t"); (err == nil) != ok {
			t.Errorf("%s: err %v", base, err)
		}
	}
}
