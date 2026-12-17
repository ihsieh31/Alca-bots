package llmproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/governance"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
)

const validBody = `{"model":"example","max_tokens":10,"messages":[{"role":"user","content":"synthetic"}]}`

var testBucket = governance.BudgetBucket{UserID: "test-user", Month: "2026-12"}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func setup(t *testing.T, transport transportFunc) (http.Handler, *governance.BudgetLedger) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "db.sqlite"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(context.Background(), []store.MigrationSet{governance.BudgetMigrations()}); err != nil {
		t.Fatal(err)
	}
	ledger := governance.NewBudgetLedger(db)
	h, err := newHandler(Config{
		Ledger: ledger,
		Authenticate: func(_ context.Context, token string) (Run, error) {
			if token != "fake-run-token" {
				return Run{}, errors.New("denied")
			}
			return Run{UserID: testBucket.UserID, ID: "test-run", BillingMonth: testBucket.Month}, nil
		},
		Authorize: func(_ context.Context, _ Run, model string) (Terms, error) {
			if model != "example" {
				return Terms{}, errors.New("denied")
			}
			return Terms{Key: "fake-upstream-key", Limit: 120, MaxInputTokens: 100, MaxOutputTokens: 10, InputRate: 1, OutputRate: 2}, nil
		},
	}, transport)
	if err != nil {
		t.Fatal(err)
	}
	return h, ledger
}

func send(h http.Handler, path, token, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Idempotency-Key", id)
	r.Header.Set("X-Secret-Client-Header", "not-forwarded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestReserveBeforeForwardSettleAndDeduplicate(t *testing.T) {
	var calls atomic.Int32
	entered := make(chan struct{})
	finish := make(chan struct{})
	h, ledger := setup(t, func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) != 1 {
			return nil, errors.New("unexpected send")
		}
		close(entered)
		<-finish
		if r.URL.String() != endpoint || r.Header.Get("x-api-key") != "fake-upstream-key" ||
			r.Header.Get("Authorization") != "" || r.Header.Get("X-Secret-Client-Header") != "" ||
			r.Header.Get("Idempotency-Key") != "" || r.GetBody != nil {
			return nil, errors.New("wrong upstream binding")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":40,"output_tokens":4}}`))}, nil
	})
	done := make(chan int, 1)
	go func() { done <- send(h, "/anthropic/v1/messages", "fake-run-token", "a", validBody).Code }()
	select {
	case <-entered:
	case unexpected := <-done:
		t.Fatalf("first returned %d before reaching upstream", unexpected)
	case <-time.After(3 * time.Second):
		close(finish)
		t.Fatal("upstream not reached")
	}
	b, err := ledger.Balance(context.Background(), testBucket)
	if err != nil || b.Reserved != 120 {
		t.Errorf("before forward %+v %v", b, err)
	}
	if w := send(h, "/anthropic/v1/messages", "fake-run-token", "b", validBody); w.Code != 429 {
		t.Errorf("other request status %d", w.Code)
	}
	if w := send(h, "/anthropic/v1/messages", "fake-run-token", "a", validBody); w.Code != 409 {
		t.Errorf("duplicate status %d", w.Code)
	}
	close(finish)
	if code := <-done; code != 200 {
		t.Fatalf("first returned %d", code)
	}
	b, err = ledger.Balance(context.Background(), testBucket)
	if err != nil || b.Reserved != 0 || b.Settled != 48 || calls.Load() != 1 {
		t.Fatalf("balance %+v calls %d error %v", b, calls.Load(), err)
	}
}

func TestUnknownOutcomeNeverRetriesOrReleases(t *testing.T) {
	for _, scenario := range []string{"network", "redirect", "missing-usage", "cached"} {
		t.Run(scenario, func(t *testing.T) {
			calls := 0
			h, l := setup(t, func(*http.Request) (*http.Response, error) {
				calls++
				switch scenario {
				case "network":
					return nil, errors.New("unknown")
				case "redirect":
					return &http.Response{StatusCode: 307, Body: http.NoBody, Header: http.Header{"Location": {"https://example.org"}}}, nil
				case "cached":
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":8,"output_tokens":1,"cache_read_input_tokens":4}}`))}, nil
				default:
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":1}}`))}, nil
				}
			})
			if w := send(h, "/anthropic/v1/messages", "fake-run-token", "a", validBody); w.Code != 502 {
				t.Fatalf("status %d", w.Code)
			}
			if w := send(h, "/anthropic/v1/messages", "fake-run-token", "a", validBody); w.Code != 409 {
				t.Fatalf("repeat %d", w.Code)
			}
			b, err := l.Balance(context.Background(), testBucket)
			if err != nil || b.Reserved != 120 || b.Settled != 0 || calls != 1 {
				t.Fatalf("hold %+v calls %d error %v", b, calls, err)
			}
		})
	}
}

func TestUnauthorizedOrUnsupportedRequestsDoNotSpend(t *testing.T) {
	h, l := setup(t, func(*http.Request) (*http.Response, error) {
		t.Error("unauthorized upstream request")
		return nil, fmt.Errorf("unexpected")
	})
	for _, test := range []struct {
		path, token, id, body string
		code                  int
	}{
		{"/other", "fake-run-token", "a", validBody, 404},
		{"/anthropic/v1/messages", "wrong", "a", validBody, 401},
		{"/anthropic/v1/messages", "fake-run-token", "", validBody, 400},
		{"/anthropic/v1/messages", "fake-run-token", "a", strings.Replace(validBody, "example", "other", 1), 403},
		{"/anthropic/v1/messages", "fake-run-token", "a", strings.Replace(validBody, `"model"`, `"base_url"`, 1), 400},
		{"/anthropic/v1/messages", "fake-run-token", "a", strings.Replace(validBody, `"model"`, `"stream":true,"model"`, 1), 400},
	} {
		if w := send(h, test.path, test.token, test.id, test.body); w.Code != test.code {
			t.Errorf("expected %d got %d", test.code, w.Code)
		}
	}
	if b, err := l.Balance(context.Background(), testBucket); err != nil || b != (governance.BudgetBalance{}) {
		t.Fatalf("%+v %v", b, err)
	}
}
