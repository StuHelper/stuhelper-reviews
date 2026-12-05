package reviews

import (
	"context"
	"math"
)

const maximumHeatWindowDays = 366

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
	WindowDays      int
}

type HeatWeightSettings struct {
	Revision           int64       `json:"revision"`
	Weights            HeatWeights `json:"weights"`
	WindowDays         *int        `json:"window_days,omitempty"`
	VerifiedWindowDays *int        `json:"verified_window_days,omitempty"`
}

func (s *Service) AdminHeatWeights(ctx context.Context, p Principal) (HeatWeightSettings, error) {
	return s.adminHeatWeights(ctx, p, false)
}

func (s *Service) AdminHeatWeightsWithWindow(ctx context.Context, p Principal) (HeatWeightSettings, error) {
	return s.adminHeatWeights(ctx, p, true)
}

func (s *Service) adminHeatWeights(ctx context.Context, p Principal, includeWindow bool) (HeatWeightSettings, error) {
	if _, err := s.authorize(ctx, p, "configure", globalPresentation); err != nil {
		return HeatWeightSettings{}, err
	}
	current, err := s.CurrentRankingPolicy(ctx)
	if err != nil {
		return HeatWeightSettings{}, err
	}
	out := HeatWeightSettings{Revision: current.Revision, Weights: current.Weights}
	if includeWindow && current.WindowDays > 0 {
		if verified, err := s.verifiedHeatWindowDays(ctx); err == nil && verified > 0 {
			out.VerifiedWindowDays = &verified
		}
		out.WindowDays = &current.WindowDays
	}
	return out, nil
}

func (s *Service) SaveHeatWeights(ctx context.Context, p Principal, key string, in HeatWeightSettings) (HeatWeightSettings, error) {
	if in.Revision < 0 || !in.Weights.valid() {
		return HeatWeightSettings{}, ErrInput
	}
	reason := "heat_weights_updated"
	if in.WindowDays != nil {
		if *in.WindowDays < 1 || *in.WindowDays > maximumHeatWindowDays {
			return HeatWeightSettings{}, inputFieldErr("invalid_heat_window", "window_days")
		}
		reason = "heat_window_updated"
	}
	in.VerifiedWindowDays = nil
	err := s.publishRankingPolicy(ctx, p, key, rankingUpdate{
		operation: "heat-weights", reason: reason, expected: in.Revision, digest: hash(in),
		validate: func(current Presentation) error {
			if in.WindowDays == nil {
				return nil
			}
			if *in.WindowDays > s.Config.HeatWindowDays {
				return inputFieldErr("invalid_heat_window", "window_days")
			}
			if *in.WindowDays <= s.effectiveHeatWindowDays(current) {
				return nil
			}
			verified, err := s.verifiedHeatWindowDays(ctx)
			if err != nil {
				return ErrUnavailable
			}
			if *in.WindowDays > verified {
				return conflictStateErr("heat_window_uncovered", "window_days")
			}
			return nil
		},
		apply: func(current *Presentation) {
			current.HeatWeights = &in.Weights
			if in.WindowDays != nil {
				current.HeatWindowDays = in.WindowDays
			}
		},
	})
	if err != nil {
		return HeatWeightSettings{}, err
	}
	in.Revision++
	return in, nil
}

func (s *Service) effectiveHeatWindowDays(current Presentation) int {
	deployed := s.Config.HeatWindowDays
	if current.HeatWindowDays == nil {
		return deployed
	}
	return min(deployed, *current.HeatWindowDays)
}

func (s *Service) verifiedHeatWindowDays(ctx context.Context) (int, error) {
	if s.VerifiedHeatWindowDays == nil {
		return 0, nil
	}
	days, err := s.VerifiedHeatWindowDays(ctx)
	return min(days, s.Config.HeatWindowDays), err
}
