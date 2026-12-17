// Package llmproxy contains the isolated M3 paid-request forwarding path.
package llmproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/governance"
)

const endpoint = "https://api.anthropic.com/v1/messages"
const requestLimit = 1 << 20
const responseLimit = 4 << 20

var requestID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// Run is returned by the trusted run-token authenticator, not the request
// body. It binds the payer and billing month for retries of one run.
type Run struct{ UserID, ID, BillingMonth string }

// Terms are returned by the trusted authorization/credential adapter for
// this run and model. Rates use integer USD micros per token (round up).
// MaxInputTokens is a conservative provider/model input ceiling, not a
// client-provided estimate; all forwarded fields must fit that ceiling.
type Terms struct {
	Key                             string
	Limit                           governance.BudgetAmount
	MaxInputTokens, MaxOutputTokens int64
	InputRate, OutputRate           governance.BudgetAmount
}

type Ledger interface {
	Reserve(context.Context, governance.BudgetBucket, string, governance.BudgetAmount, governance.BudgetAmount) error
	Settle(context.Context, governance.BudgetBucket, string, governance.BudgetAmount) error
}

type Config struct {
	Authenticate func(context.Context, string) (Run, error)
	Authorize    func(context.Context, Run, string) (Terms, error)
	Ledger       Ledger
}

type handler struct {
	cfg       Config
	transport http.RoundTripper
}

func New(cfg Config) (http.Handler, error) {
	return newHandler(cfg, http.DefaultTransport)
}

func newHandler(cfg Config, transport http.RoundTripper) (http.Handler, error) {
	if cfg.Authenticate == nil || cfg.Authorize == nil || cfg.Ledger == nil || transport == nil {
		return nil, errors.New("llmproxy: missing trusted dependencies")
	}
	return &handler{cfg, transport}, nil
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}
type messageRequest struct {
	Model     string    `json:"model"`
	MaxTokens int64     `json:"max_tokens"`
	Messages  []message `json:"messages"`
	System    string    `json:"system,omitempty"`
}
type responseUsage struct {
	Input      *int64 `json:"input_tokens"`
	Output     *int64 `json:"output_tokens"`
	CacheRead  int64  `json:"cache_read_input_tokens"`
	CacheWrite int64  `json:"cache_creation_input_tokens"`
}
type providerResponse struct {
	Usage *responseUsage `json:"usage"`
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/anthropic/v1/messages" || r.URL.RawQuery != "" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		replyError(w, 401, "invalid_run")
		return
	}
	run, err := h.cfg.Authenticate(r.Context(), token)
	if err != nil || run.UserID == "" || !requestID.MatchString(run.ID) {
		replyError(w, 401, "invalid_run")
		return
	}
	id := r.Header.Get("Idempotency-Key")
	if !requestID.MatchString(id) {
		replyError(w, 400, "invalid_request_id")
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, requestLimit))
	dec.DisallowUnknownFields()
	var in messageRequest
	if err := dec.Decode(&in); err != nil || in.Model == "" || in.MaxTokens <= 0 || len(in.Messages) == 0 {
		replyError(w, 400, "invalid_payload")
		return
	}
	var tail any
	if err := dec.Decode(&tail); err != io.EOF {
		replyError(w, 400, "invalid_payload")
		return
	}
	for _, msg := range in.Messages {
		if (msg.Role != "user" && msg.Role != "assistant") || msg.Content == "" {
			replyError(w, 400, "invalid_payload")
			return
		}
	}
	terms, err := h.cfg.Authorize(r.Context(), run, in.Model)
	if err != nil || terms.Key == "" || terms.MaxInputTokens <= 0 || terms.MaxOutputTokens < in.MaxTokens {
		replyError(w, 403, "model_not_authorized")
		return
	}
	quote, ok := cost(terms.MaxInputTokens, in.MaxTokens, terms)
	if !ok || quote <= 0 {
		replyError(w, 503, "invalid_pricing")
		return
	}
	body, err := json.Marshal(in)
	if err != nil {
		replyError(w, 400, "invalid_payload")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	upstream, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		replyError(w, 503, "proxy_unavailable")
		return
	}
	// Remove body replay capability and do not forward the caller's headers.
	upstream.GetBody = nil
	upstream.Header.Set("Content-Type", "application/json")
	upstream.Header.Set("anthropic-version", "2023-06-01")
	upstream.Header.Set("x-api-key", terms.Key)
	bucket := governance.BudgetBucket{UserID: run.UserID, Month: run.BillingMonth}
	ledgerID := run.ID + ":" + id
	switch err := h.cfg.Ledger.Reserve(ctx, bucket, ledgerID, terms.Limit, quote); {
	case errors.Is(err, governance.ErrBudgetExceeded):
		replyError(w, 429, "budget_exhausted")
		return
	case errors.Is(err, governance.ErrBudgetAlreadyAdmitted), errors.Is(err, governance.ErrBudgetConflict):
		replyError(w, 409, "request_already_admitted")
		return
	case err != nil:
		replyError(w, 503, "budget_unavailable")
		return
	}

	// Exactly one application-level send attempt. Never follow redirects or
	// refund an unknown outcome: the provider might have processed the request.
	resp, err := h.transport.RoundTrip(upstream)
	if err != nil {
		replyError(w, 502, "upstream_outcome_unknown")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		replyError(w, 502, "upstream_outcome_unknown")
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
	if err != nil || len(data) > responseLimit {
		replyError(w, 502, "upstream_outcome_unknown")
		return
	}
	var report providerResponse
	if err := json.Unmarshal(data, &report); err != nil || report.Usage == nil ||
		report.Usage.Input == nil || report.Usage.Output == nil ||
		report.Usage.CacheRead != 0 || report.Usage.CacheWrite != 0 {
		replyError(w, 502, "upstream_usage_unverified")
		return
	}
	amount, ok := cost(*report.Usage.Input, *report.Usage.Output, terms)
	if !ok {
		replyError(w, 502, "upstream_usage_unverified")
		return
	}
	settleCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer finish()
	if err := h.cfg.Ledger.Settle(settleCtx, bucket, ledgerID, amount); err != nil {
		replyError(w, 503, "settlement_unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func cost(input, output int64, t Terms) (governance.BudgetAmount, bool) {
	ir, or := int64(t.InputRate), int64(t.OutputRate)
	if input < 0 || output < 0 || ir <= 0 || or <= 0 || input > math.MaxInt64/ir {
		return 0, false
	}
	a := input * ir
	if output > (math.MaxInt64-a)/or {
		return 0, false
	}
	return governance.BudgetAmount(a + output*or), true
}

func replyError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": code, "message": code}})
}
