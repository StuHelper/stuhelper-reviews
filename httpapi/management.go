package httpapi

import (
	"net/http"
	"strconv"

	r "github.com/StuHelper/stuhelper-reviews"
)

func (h Handler) managementRoutes(m *http.ServeMux) {
	h.heatWeightRoutes(m)
	m.HandleFunc("GET /api/v1/reviews/admin/recommendation-policy", func(w http.ResponseWriter, req *http.Request) {
		p, ok := h.principal(w, req, true)
		if !ok {
			return
		}
		v, err := h.Service.AdminRecommendationPolicy(req.Context(), p)
		respondPrivate(w, req, v, err)
	})
	m.HandleFunc("PUT /api/v1/reviews/admin/recommendation-policy", func(w http.ResponseWriter, req *http.Request) {
		p, ok := h.principal(w, req, true)
		if !ok {
			return
		}
		var in struct {
			r.RecommendationSettings
			Revision *int64 `json:"revision"`
		}
		if err := decode(w, req, &in); err != nil {
			respond(w, nil, err)
			return
		}
		if in.Revision == nil {
			respond(w, nil, r.ErrInput)
			return
		}
		in.RecommendationSettings.Revision = *in.Revision
		v, err := h.Service.SaveRecommendationPolicy(req.Context(), p, req.Header.Get("Idempotency-Key"), in.RecommendationSettings)
		respond(w, v, err)
	})
	m.HandleFunc("GET /api/v1/reviews/admin/entries/{id}/history", func(w http.ResponseWriter, req *http.Request) {
		p, ok := h.principal(w, req, true)
		if !ok {
			return
		}
		n, e := limit(req)
		if e != nil {
			respond(w, nil, e)
			return
		}
		var before int64
		if v := req.URL.Query().Get("before"); v != "" {
			before, e = strconv.ParseInt(v, 10, 64)
			if e != nil {
				respond(w, nil, r.ErrInput)
				return
			}
		}
		appends, e := flagRequested(req, "include_appends")
		if e != nil {
			respond(w, nil, e)
			return
		}
		includeDetails, e := flagRequested(req, "include_moderation_details")
		if e != nil {
			respond(w, nil, e)
			return
		}
		id, e := h.Service.ResolvePublicID(req.Context(), req.PathValue("id"))
		if e != nil {
			respond(w, nil, e)
			return
		}
		v, e := h.Service.History(req.Context(), p, id, before, n)
		if e == nil {
			_, e = h.publicAdminEntries(req.Context(), v, "", "")
		}
		if !appends {
			for i := range v {
				v[i].Appends = nil
			}
		}
		if !includeDetails {
			for i := range v {
				omitModerationDetails(&v[i])
			}
		}
		respond(w, v, e)
	})

	m.HandleFunc("GET /api/v1/reviews/presentation", func(w http.ResponseWriter, req *http.Request) {
		p, ok := h.principal(w, req, true)
		if !ok {
			return
		}
		v, e := h.Service.ReadPresentation(req.Context(), p, req.URL.Query().Get("school_id"))
		respondPrivate(w, req, v, e)
	})
	m.HandleFunc("GET /api/v1/reviews/admin/presentation", func(w http.ResponseWriter, req *http.Request) {
		p, ok := h.principal(w, req, true)
		if !ok {
			return
		}
		v, e := h.Service.AdminPresentation(req.Context(), p, req.URL.Query().Get("school_id"))
		respondPrivate(w, req, v, e)
	})
	m.HandleFunc("PUT /api/v1/reviews/admin/presentation", func(w http.ResponseWriter, req *http.Request) {
		p, ok := h.principal(w, req, true)
		if !ok {
			return
		}
		var in r.Presentation
		if e := decode(w, req, &in); e != nil {
			respond(w, nil, e)
			return
		}
		if schools, present := req.URL.Query()["school_id"]; present && (len(schools) != 1 || schools[0] != in.SchoolID) {
			respond(w, nil, r.ErrInput)
			return
		}
		v, e := h.Service.SavePresentation(req.Context(), p, req.Header.Get("Idempotency-Key"), in)
		respond(w, v, e)
	})
	m.HandleFunc("POST /api/v1/reviews/admin/entries/{id}/attribution", func(w http.ResponseWriter, req *http.Request) {
		p, ok := h.principal(w, req, true)
		if !ok {
			return
		}
		if !r.ValidIdempotencyKey(req.Header.Get("Idempotency-Key")) {
			respond(w, nil, r.ErrInput)
			return
		}
		var in struct {
			TeacherIDs []string `json:"teacher_ids"`
		}
		if e := decode(w, req, &in); e != nil {
			respond(w, nil, e)
			return
		}
		if in.TeacherIDs == nil {
			respond(w, nil, r.ErrInput)
			return
		}
		id, e := h.Service.ResolvePublicID(req.Context(), req.PathValue("id"))
		if e != nil {
			respond(w, nil, e)
			return
		}
		v, e := h.Service.PreviewAttribution(req.Context(), p, id, in.TeacherIDs)
		respond(w, v, e)
	})
}
