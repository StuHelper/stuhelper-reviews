package httpapi

import (
	"net/http"

	r "github.com/StuHelper/stuhelper-reviews"
)

func (h Handler) heatWeightRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/reviews/admin/heat-weights", func(w http.ResponseWriter, req *http.Request) {
		p, ok := h.principal(w, req, true)
		if !ok {
			return
		}
		out, err := h.Service.AdminHeatWeights(req.Context(), p)
		respond(w, out, err)
	})
	m.HandleFunc("PUT /api/v1/reviews/admin/heat-weights", func(w http.ResponseWriter, req *http.Request) {
		p, ok := h.principal(w, req, true)
		if !ok {
			return
		}
		var in struct {
			Revision *int64 `json:"revision"`
			Weights  struct {
				View        *float64 `json:"view_weight"`
				Favorite    *float64 `json:"favorite_weight"`
				Review      *float64 `json:"review_weight"`
				Interaction *float64 `json:"interaction_weight"`
			} `json:"weights"`
		}
		if err := decode(w, req, &in); err != nil {
			respond(w, nil, err)
			return
		}
		weights := in.Weights
		if in.Revision == nil || weights.View == nil || weights.Favorite == nil || weights.Review == nil || weights.Interaction == nil {
			respond(w, nil, r.ErrInput)
			return
		}
		out, err := h.Service.SaveHeatWeights(req.Context(), p, req.Header.Get("Idempotency-Key"), r.HeatWeightSettings{
			Revision: *in.Revision,
			Weights: r.HeatWeights{
				ViewWeight: *weights.View, FavoriteWeight: *weights.Favorite,
				ReviewWeight: *weights.Review, InteractionWeight: *weights.Interaction,
			},
		})
		respond(w, out, err)
	})
}
