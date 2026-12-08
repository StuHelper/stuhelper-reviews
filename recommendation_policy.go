package reviews

import (
	"context"
	"errors"
	"time"
)

const globalPresentation = "*"

type RecommendationSettings struct {
	Revision              int64   `json:"revision"`
	MinimumSamples        int     `json:"minimum_samples"`
	StronglyRecommendedAt float64 `json:"strongly_recommended_at"`
	RecommendedAt         float64 `json:"recommended_at"`
	AverageAt             float64 `json:"average_at"`
}

func (in RecommendationSettings) policy() RecommendationPolicy {
	return RecommendationPolicy{"Accepted", in.MinimumSamples, in.StronglyRecommendedAt, in.RecommendedAt, in.AverageAt}
}

func recommendationSettings(p RecommendationPolicy, revision int64) RecommendationSettings {
	return RecommendationSettings{revision, p.MinimumSamples, p.StronglyRecommendedAt, p.RecommendedAt, p.AverageAt}
}

func (s *Service) CurrentRecommendationPolicy(ctx context.Context) (RecommendationPolicy, int64, error) {
	current, err := s.CurrentRankingPolicy(ctx)
	return current.Recommendations, current.Revision, err
}

// CurrentRankingPolicy reads the weights, recommendation thresholds and display window together.
func (s *Service) CurrentRankingPolicy(ctx context.Context) (RankingPolicy, error) {
	var row Presentation
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		var err error
		row, err = t.Presentation(globalPresentation)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	})
	if err != nil {
		return RankingPolicy{}, err
	}
	policy := RankingPolicy{Recommendations: s.Config.Recommendations, Weights: s.Config.HeatWeights, Revision: row.Revision}
	policy.WindowDays = s.effectiveHeatWindowDays(row)
	if policy.Weights == (HeatWeights{}) {
		policy.Weights = DefaultHeatWeights()
	}
	if row.HeatWeights != nil {
		policy.Weights = *row.HeatWeights
	}
	if row.RecommendationThresholds != nil {
		policy.Recommendations = *row.RecommendationThresholds
	}
	if !policy.Recommendations.valid() || !policy.Weights.valid() {
		return RankingPolicy{}, ErrUnavailable
	}
	return policy, nil
}

func (s *Service) AdminRecommendationPolicy(ctx context.Context, p Principal) (RecommendationSettings, error) {
	if _, err := s.authorize(ctx, p, "configure", globalPresentation); err != nil {
		return RecommendationSettings{}, err
	}
	policy, revision, err := s.CurrentRecommendationPolicy(ctx)
	if err != nil {
		return RecommendationSettings{}, err
	}
	return recommendationSettings(policy, revision), nil
}

func (s *Service) SaveRecommendationPolicy(ctx context.Context, p Principal, key string, in RecommendationSettings) (RecommendationSettings, error) {
	policy := in.policy()
	if in.Revision < 0 || !policy.valid() {
		return RecommendationSettings{}, ErrInput
	}
	saved := recommendationSettings(policy, in.Revision+1)
	err := s.publishRankingPolicy(ctx, p, key, rankingUpdate{
		operation: "recommendation-policy", reason: "recommendation_policy_updated", expected: in.Revision, digest: hash(in),
		apply: func(current *Presentation) { current.RecommendationThresholds = &policy },
	})
	if err != nil {
		return RecommendationSettings{}, err
	}
	s.invalidateSummaryCache()
	return saved, nil
}

type rankingUpdate struct {
	operation, reason, digest string
	expected                  int64
	validate                  func(Presentation) error
	apply                     func(*Presentation)
}

func (s *Service) publishRankingPolicy(ctx context.Context, p Principal, key string, update rankingUpdate) error {
	if !ValidIdempotencyKey(key) {
		return inputFieldErr("invalid_idempotency_key", "idempotency_key")
	}
	if _, err := s.authorize(ctx, p, "configure", globalPresentation); err != nil {
		return err
	}
	request := hash([]string{p.Subject, update.operation, key})
	return s.Repo.Transaction(ctx, func(t Transaction) error {
		if err := t.Lock("presentation:" + globalPresentation); err != nil {
			return err
		}
		replay, err := t.Replay(request)
		if err == nil && s.now().Before(replay.Until) {
			if replay.Digest != update.digest {
				return idempotencyConflictErr()
			}
			return nil
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		current, err := t.Presentation(globalPresentation)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if current.Revision != update.expected {
			return revisionConflictErr(current.Revision)
		}
		if update.validate != nil {
			if err := update.validate(current); err != nil {
				return err
			}
		}
		current.SchoolID = globalPresentation
		current.Revision++
		update.apply(&current)
		if current.RatingTexts == nil {
			current.RatingTexts = map[string][][]string{}
		}
		if err = t.SavePresentation(current); err != nil {
			return err
		}
		now := s.now()
		if err := t.Event(Event{ID: request, Type: "reviews.presentation.v1", Subject: globalPresentation, SchoolID: globalPresentation, Actor: p.Subject, Revision: current.Revision, At: now, Reason: update.reason}); err != nil {
			return err
		}
		return t.SaveReplay(request, Replay{Owner: p.Subject, Digest: update.digest, ObjectID: globalPresentation, Until: now.Add(24 * time.Hour)})
	})
}
