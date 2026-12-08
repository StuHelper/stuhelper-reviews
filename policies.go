package reviews

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/StuHelper/stuhelper-platform/policy"
)

const (
	PolicyEditWithdrawWindowSeconds = "reviews.edit_withdraw_window_seconds"
	PolicyWithdrawnDraftTTLSeconds  = "reviews.withdrawn_draft_ttl_seconds"
	PolicyDraftMaxPerUser           = "reviews.draft_max_per_user"
	PolicyAppendMaxPerReview        = "reviews.append_max_per_review"
	PolicyAppendCooldownSeconds     = "reviews.append_cooldown_seconds"
	PolicyLowScoreFoldThreshold     = "reviews.low_score_fold_threshold"
	PolicyFAQMinReadSeconds         = "reviews.faq_min_read_seconds"

	defaultEditWithdrawWindowSeconds = 300
	defaultWithdrawnDraftTTLSeconds  = 86400
	defaultDraftMaxPerUser           = 20
	defaultAppendMaxPerReview        = 5
	defaultAppendCooldownSeconds     = 3600
	defaultLowScoreFoldThreshold     = -10
	defaultFAQMinReadSeconds         = 20
)

// PolicyDescriptors returns all dynamic configuration descriptors owned by reviews.
func PolicyDescriptors() []policy.Descriptor {
	editMin, editMax := int64(60), int64(3600)
	ttlMin, ttlMax := int64(3600), int64(604800)
	draftMin, draftMax := int64(1), int64(100)
	appendMin, appendMax := int64(1), int64(10)
	coolMin, coolMax := int64(0), int64(86400)
	foldMin, foldMax := int64(-100), int64(-1)
	faqMin, faqMax := int64(5), int64(120)
	return []policy.Descriptor{
		{
			Key: PolicyEditWithdrawWindowSeconds, Module: "reviews", Scope: policy.SchoolOverridable,
			ValueType: policy.DurationSeconds, Unit: "seconds",
			Default: json.RawMessage(strconv.Itoa(defaultEditWithdrawWindowSeconds)),
			Min:     &editMin, Max: &editMax,
			TitleKey: "policy.reviews.edit_withdraw_window_seconds.title", DescriptionKey: "policy.reviews.edit_withdraw_window_seconds.description",
		},
		{
			Key: PolicyWithdrawnDraftTTLSeconds, Module: "reviews", Scope: policy.Global,
			ValueType: policy.DurationSeconds, Unit: "seconds",
			Default: json.RawMessage(strconv.Itoa(defaultWithdrawnDraftTTLSeconds)),
			Min:     &ttlMin, Max: &ttlMax,
			TitleKey: "policy.reviews.withdrawn_draft_ttl_seconds.title", DescriptionKey: "policy.reviews.withdrawn_draft_ttl_seconds.description",
		},
		{
			Key: PolicyDraftMaxPerUser, Module: "reviews", Scope: policy.Global,
			ValueType: policy.Int, Unit: "items",
			Default: json.RawMessage(strconv.Itoa(defaultDraftMaxPerUser)),
			Min:     &draftMin, Max: &draftMax,
			TitleKey: "policy.reviews.draft_max_per_user.title", DescriptionKey: "policy.reviews.draft_max_per_user.description",
		},
		{
			Key: PolicyAppendMaxPerReview, Module: "reviews", Scope: policy.SchoolOverridable,
			ValueType: policy.Int, Unit: "items",
			Default: json.RawMessage(strconv.Itoa(defaultAppendMaxPerReview)),
			Min:     &appendMin, Max: &appendMax,
			TitleKey: "policy.reviews.append_max_per_review.title", DescriptionKey: "policy.reviews.append_max_per_review.description",
		},
		{
			Key: PolicyAppendCooldownSeconds, Module: "reviews", Scope: policy.SchoolOverridable,
			ValueType: policy.DurationSeconds, Unit: "seconds",
			Default: json.RawMessage(strconv.Itoa(defaultAppendCooldownSeconds)),
			Min:     &coolMin, Max: &coolMax,
			TitleKey: "policy.reviews.append_cooldown_seconds.title", DescriptionKey: "policy.reviews.append_cooldown_seconds.description",
		},
		{
			Key: PolicyLowScoreFoldThreshold, Module: "reviews", Scope: policy.SchoolOverridable,
			ValueType: policy.Int, Unit: "score",
			Default: json.RawMessage(strconv.Itoa(defaultLowScoreFoldThreshold)),
			Min:     &foldMin, Max: &foldMax,
			TitleKey: "policy.reviews.low_score_fold_threshold.title", DescriptionKey: "policy.reviews.low_score_fold_threshold.description",
		},
		{
			Key: PolicyFAQMinReadSeconds, Module: "reviews", Scope: policy.Global,
			ValueType: policy.DurationSeconds, Unit: "seconds",
			Default: json.RawMessage(strconv.Itoa(defaultFAQMinReadSeconds)),
			Min:     &faqMin, Max: &faqMax,
			TitleKey: "policy.reviews.faq_min_read_seconds.title", DescriptionKey: "policy.reviews.faq_min_read_seconds.description",
		},
	}
}

func (s *Service) editWindowFor(ctx context.Context, school string) (time.Duration, error) {
	if s.Policies == nil {
		return s.Config.EditWindow, nil
	}
	sec, err := (policy.Getter[int]{Store: s.Policies, Key: PolicyEditWithdrawWindowSeconds}).Get(ctx, school)
	if err != nil {
		return 0, ErrUnavailable
	}
	return time.Duration(sec) * time.Second, nil
}

func (s *Service) draftLifetimeFor(ctx context.Context) (time.Duration, error) {
	if s.Policies == nil {
		return s.Config.DraftLifetime, nil
	}
	sec, err := (policy.Getter[int]{Store: s.Policies, Key: PolicyWithdrawnDraftTTLSeconds}).Get(ctx, "")
	if err != nil {
		return 0, ErrUnavailable
	}
	return time.Duration(sec) * time.Second, nil
}

func (s *Service) maxDraftsFor(ctx context.Context) (int, error) {
	if s.Policies == nil {
		return s.maxDrafts(), nil
	}
	n, err := (policy.Getter[int]{Store: s.Policies, Key: PolicyDraftMaxPerUser}).Get(ctx, "")
	if err != nil {
		return 0, ErrUnavailable
	}
	return n, nil
}

func (s *Service) maxAppendsFor(ctx context.Context, school string) (int, error) {
	if s.Policies == nil {
		return s.maxAppends(), nil
	}
	n, err := (policy.Getter[int]{Store: s.Policies, Key: PolicyAppendMaxPerReview}).Get(ctx, school)
	if err != nil {
		return 0, ErrUnavailable
	}
	return n, nil
}

func (s *Service) appendCooldownFor(ctx context.Context, school string) (time.Duration, error) {
	if s.Policies == nil {
		return s.Config.AppendCooldown, nil
	}
	sec, err := (policy.Getter[int]{Store: s.Policies, Key: PolicyAppendCooldownSeconds}).Get(ctx, school)
	if err != nil {
		return 0, ErrUnavailable
	}
	return time.Duration(sec) * time.Second, nil
}

// LowScoreFoldThreshold resolves the net vote threshold below which reviews fold by default.
func (s *Service) LowScoreFoldThreshold(ctx context.Context, school string) (int, error) {
	if s.Policies == nil {
		return defaultLowScoreFoldThreshold, nil
	}
	v, err := (policy.Getter[int]{Store: s.Policies, Key: PolicyLowScoreFoldThreshold, UseLastKnown: true}).Get(ctx, school)
	if err != nil {
		return 0, ErrUnavailable
	}
	return v, nil
}

// FAQMinReadDuration resolves the minimum reading time before confirming the course review FAQ.
func (s *Service) FAQMinReadDuration(ctx context.Context) (time.Duration, error) {
	if s.Policies == nil {
		return defaultFAQMinReadSeconds * time.Second, nil
	}
	sec, err := (policy.Getter[int]{Store: s.Policies, Key: PolicyFAQMinReadSeconds}).Get(ctx, "")
	if err != nil {
		return 0, ErrUnavailable
	}
	return time.Duration(sec) * time.Second, nil
}
