package httpapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/StuHelper/stuhelper-platform/transport"
	r "github.com/StuHelper/stuhelper-reviews"
)

func matchesIfNoneMatchLine(line, tag string) bool {
	trimmed := strings.Trim(line, " \t")
	if trimmed == "*" {
		return true
	}
	line = trimmed
	for emptyElements := 0; line != ""; {
		line = strings.TrimLeft(line, " \t")
		if line == "" {
			return false
		}
		if line[0] == ',' {
			emptyElements++
			if emptyElements > 32 {
				return false
			}
			line = line[1:]
			continue
		}
		if strings.HasPrefix(line, "W/") {
			line = line[2:]
		}
		if !strings.HasPrefix(line, `"`) {
			return false
		}
		closeQuote := strings.IndexByte(line[1:], '"')
		if closeQuote < 0 {
			return false
		}
		token, rest := line[:closeQuote+2], strings.TrimLeft(line[closeQuote+2:], " \t")
		if rest != "" && rest[0] != ',' {
			return false
		}
		if token == tag {
			return true
		}
		if rest == "" {
			return false
		}
		line = rest[1:]
	}
	return false
}

func matchesConditionalETag(req *http.Request, scopeVary, etagRevision string) bool {
	if req == nil || (req.Method != http.MethodGet && req.Method != http.MethodHead) || scopeVary == "" || etagRevision == "" {
		return false
	}
	headers := req.Header.Values("If-None-Match")
	if len(headers) == 0 {
		return false
	}
	enc := base64.RawURLEncoding.EncodeToString
	scope := sha256.Sum256([]byte(scopeVary))
	tag := `"v1:` + enc(scope[:]) + ":" + enc([]byte(etagRevision)) + `"`
	for _, line := range headers {
		if matchesIfNoneMatchLine(line, tag) {
			return true
		}
	}
	return false
}

func (h Handler) summaries(w http.ResponseWriter, req *http.Request) {
	p, ok := h.communityReader(w, req)
	if !ok {
		return
	}
	query := req.URL.Query()
	charts := false
	if value := query.Get("include_charts"); value != "" {
		var err error
		charts, err = strconv.ParseBool(value)
		if err != nil {
			respond(w, nil, r.ErrInput)
			return
		}
	}
	var school string
	etagRev, load, err := h.Service.ReadSummariesConditional(r.WithResolvedSchool(req.Context(), &school), p, query.Get("kind"), strings.Split(query.Get("ids"), ","), charts)
	if err != nil {
		respond(w, nil, err)
		return
	}
	scopeVary := "reviews/summaries:" + p.Subject + ":" + school + ":" + req.URL.RawQuery
	if matchesConditionalETag(req, scopeVary, etagRev) {
		transport.RespondConditionalJSON(w, req, transport.ConditionalOptions{
			ScopeVary:    scopeVary,
			ETagRevision: etagRev,
			Public:       false,
			ComputeBody: func() (any, error) {
				payload, err := load()
				if err != nil {
					return nil, err
				}
				return json.RawMessage(payload.RawJSON), nil
			},
		})
		return
	}
	payload, err := load()
	if err != nil {
		respond(w, nil, err)
		return
	}
	transport.RespondConditionalBytes(w, req, scopeVary, false, payload)
}

func (h Handler) overview(w http.ResponseWriter, req *http.Request) {
	p, ok := h.principal(w, req, true)
	if !ok {
		return
	}
	q := req.URL.Query()
	details, err := flagRequested(req, "include_own_context")
	q.Del("include_own_context")
	if err != nil || len(q) != 0 {
		respond(w, nil, r.ErrInput)
		return
	}
	v, err := h.Service.OwnOverview(req.Context(), p)
	if !details {
		for i := range v.PendingCourses.Items {
			v.PendingCourses.Items[i].DraftID = ""
		}
	}
	respond(w, v, err)
}
