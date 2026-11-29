package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	reviews "github.com/StuHelper/stuhelper-reviews"
)

type readingCoverageKey struct{}

func withReadingCoverage(ctx context.Context) context.Context {
	return context.WithValue(ctx, readingCoverageKey{}, true)
}

var scriptAgent = regexp.MustCompile(`(?i)^(python-requests|curl|go-http-client)(/[0-9]+(\.[0-9]+){0,3})?$`)

func (h Handler) checkReadingAccess(w http.ResponseWriter, req *http.Request, p reviews.Principal) bool {
	ctx, err := h.Service.CommunityReadAdmission(req.Context(), p)
	if err != nil {
		respond(w, nil, err)
		return false
	}
	*req = *req.WithContext(ctx)

	ua := req.Header.Values("User-Agent")
	script := len(ua) == 1 && scriptAgent.MatchString(strings.TrimSpace(ua[0]))
	var address netip.Addr
	if script && h.ReadingNetworkAddress != nil {
		address = h.ReadingNetworkAddress(req)
	}
	result, err := h.ReadingAccess.Check(ctx, p, script, address)
	if err != nil {
		respond(w, nil, err)
		return false
	}
	switch {
	case result.Restriction.State != "":
		writeReadingProblem(w, req, http.StatusForbidden, struct {
			Code string `json:"code"`
			reviews.ReadingState
		}{"reading_suspended", result.Restriction})
	case result.ScriptRejected:
		writeReadingProblem(w, req, http.StatusForbidden, errorResponse{Code: "automation_request_rejected"})
	case result.RetryAfter > 0:
		w.Header().Set("Retry-After", strconv.Itoa(result.RetryAfter))
		writeReadingProblem(w, req, http.StatusTooManyRequests, errorResponse{Code: "rate_limited"})
	default:
		if result.CollectCoverage && req.Method == http.MethodGet {
			*req = *req.WithContext(withReadingCoverage(req.Context()))
		}
		return true
	}
	return false
}

func writeReadingProblem(w http.ResponseWriter, req *http.Request, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if req.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(payload)
	}
}

func (h Handler) readingRoutes(m *http.ServeMux) {
	if h.ReadingAccess == nil {
		return
	}
	m.HandleFunc("GET /api/v1/reviews/me/reading-restriction", h.readingRestriction)
	m.HandleFunc("POST /api/v1/reviews/me/reading-cases/{id}/appeals", h.readingAppeal)
	m.HandleFunc("GET /api/v1/reviews/admin/reading-cases", h.readingCases)
	m.HandleFunc("GET /api/v1/reviews/admin/reading-cases/{id}", h.readingCase)
	m.HandleFunc("POST /api/v1/reviews/admin/reading-cases/{id}/decisions", h.readingDecision)
}

func (h Handler) readingRestriction(w http.ResponseWriter, req *http.Request) {
	p, ok := h.principal(w, req, true)
	if !ok {
		return
	}
	out, err := h.ReadingAccess.Current(req.Context(), p)
	respond(w, out, err)
}

func (h Handler) readingAppeal(w http.ResponseWriter, req *http.Request) {
	p, ok := h.principal(w, req, true)
	if !ok {
		return
	}
	var in struct {
		Message string `json:"message"`
	}
	if err := decode(w, req, &in); err != nil {
		respond(w, nil, err)
		return
	}
	out, err := h.ReadingAccess.Appeal(req.Context(), p, req.PathValue("id"), req.Header.Get("Idempotency-Key"), in.Message)
	if err != nil {
		respond(w, nil, err)
		return
	}
	writeReadingProblem(w, req, http.StatusAccepted, out)
}

func (h Handler) readingCases(w http.ResponseWriter, req *http.Request) {
	p, ok := h.principal(w, req, true)
	if !ok {
		return
	}
	n, err := limit(req)
	if err != nil {
		respond(w, nil, err)
		return
	}
	q := req.URL.Query()
	stage := q.Get("stage")
	if stage == "" {
		stage = "open"
	}
	out, err := h.Service.ListReadingCases(req.Context(), h.ReadingAccess, p, stage, q.Get("after"), n)
	respond(w, out, err)
}

func (h Handler) readingCase(w http.ResponseWriter, req *http.Request) {
	p, ok := h.principal(w, req, true)
	if !ok {
		return
	}
	out, err := h.Service.InspectReadingCase(req.Context(), h.ReadingAccess, p, req.PathValue("id"))
	if err == nil {
		err = h.Service.ReadingCaseActions(req.Context(), h.ReadingAccess, p, &out)
	}
	respond(w, out, err)
}

func (h Handler) readingDecision(w http.ResponseWriter, req *http.Request) {
	p, ok := h.principal(w, req, true)
	if !ok {
		return
	}
	var in reviews.ReadingDecision
	if err := decode(w, req, &in); err != nil {
		respond(w, nil, err)
		return
	}
	out, err := h.Service.MakeReadingDecision(req.Context(), h.ReadingAccess, p, req.PathValue("id"), req.Header.Get("Idempotency-Key"), in)
	if err == nil {
		err = h.Service.ReadingCaseActions(req.Context(), h.ReadingAccess, p, &out)
	}
	respond(w, out, err)
}
