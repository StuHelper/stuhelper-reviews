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

// CurrentRecommendationPolicy supplies effective thresholds to the composing
// services. The revision identifies the global presentation read in this call.
func (s *Service) CurrentRecommendationPolicy(ctx context.Context) (RecommendationPolicy, int64, error) {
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
		return RecommendationPolicy{}, 0, err
	}
	policy := s.Config.Recommendations
	if row.RecommendationThresholds != nil {
		policy = *row.RecommendationThresholds
	}
	if !policy.valid() {
		return RecommendationPolicy{}, 0, ErrUnavailable
	}
	return policy, row.Revision, nil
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
	if !ValidIdempotencyKey(key) {
		return RecommendationSettings{}, inputFieldErr("invalid_idempotency_key", "idempotency_key")
	}
	if _, err := s.authorize(ctx, p, "configure", globalPresentation); err != nil {
		return RecommendationSettings{}, err
	}
	request := hash([]string{p.Subject, "recommendation-policy", key})
	digest := hash(in)
	saved := recommendationSettings(policy, in.Revision+1)
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		if err := t.Lock("presentation:" + globalPresentation); err != nil {
			return err
		}
		replay, err := t.Replay(request)
		if err == nil && s.now().Before(replay.Until) {
			if replay.Digest != digest {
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
		if current.Revision != in.Revision {
			return revisionConflictErr(current.Revision)
		}
		current.SchoolID = globalPresentation
		current.Revision = saved.Revision
		current.RecommendationThresholds = &policy
		if current.RatingTexts == nil {
			current.RatingTexts = map[string][][]string{}
		}
		if err = t.SavePresentation(current); err != nil {
			return err
		}
		now := s.now()
		if err := t.Event(Event{ID: request, Type: "reviews.presentation.v1", Subject: globalPresentation, SchoolID: globalPresentation, Actor: p.Subject, Revision: current.Revision, At: now, Reason: "recommendation_policy_updated"}); err != nil {
			return err
		}
		return t.SaveReplay(request, Replay{Owner: p.Subject, Digest: digest, ObjectID: globalPresentation, Until: now.Add(24 * time.Hour)})
	})
	if err != nil {
		return RecommendationSettings{}, err
	}
	return saved, nil
}
