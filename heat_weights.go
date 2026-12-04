package reviews

import (
	"context"
	"math"
)

type HeatWeights struct {
	ViewWeight        float64 `json:"view_weight"`
	FavoriteWeight    float64 `json:"favorite_weight"`
	ReviewWeight      float64 `json:"review_weight"`
	InteractionWeight float64 `json:"interaction_weight"`
}

func DefaultHeatWeights() HeatWeights {
	return HeatWeights{ViewWeight: 1, FavoriteWeight: 3, ReviewWeight: 5, InteractionWeight: 1}
}

func (w HeatWeights) valid() bool {
	for _, value := range []float64{w.ViewWeight, w.FavoriteWeight, w.ReviewWeight, w.InteractionWeight} {
		if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > 1000000 {
			return false
		}
	}
	return w.ViewWeight > 0 || w.FavoriteWeight > 0 || w.ReviewWeight > 0
}

type RankingPolicy struct {
	Revision        int64
	Recommendations RecommendationPolicy
	Weights         HeatWeights
}

type HeatWeightSettings struct {
	Revision int64       `json:"revision"`
	Weights  HeatWeights `json:"weights"`
}

func (s *Service) AdminHeatWeights(ctx context.Context, p Principal) (HeatWeightSettings, error) {
	if _, err := s.authorize(ctx, p, "configure", globalPresentation); err != nil {
		return HeatWeightSettings{}, err
	}
	current, err := s.CurrentRankingPolicy(ctx)
	if err != nil {
		return HeatWeightSettings{}, err
	}
	return HeatWeightSettings{Revision: current.Revision, Weights: current.Weights}, nil
}

func (s *Service) SaveHeatWeights(ctx context.Context, p Principal, key string, in HeatWeightSettings) (HeatWeightSettings, error) {
	if in.Revision < 0 || !in.Weights.valid() {
		return HeatWeightSettings{}, ErrInput
	}
	err := s.publishRankingPolicy(ctx, p, key, rankingUpdate{
		operation: "heat-weights", reason: "heat_weights_updated", expected: in.Revision, digest: hash(in),
		apply: func(current *Presentation) { current.HeatWeights = &in.Weights },
	})
	if err != nil {
		return HeatWeightSettings{}, err
	}
	in.Revision++
	return in, nil
}
