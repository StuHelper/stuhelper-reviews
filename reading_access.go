package reviews

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	ReadingCaseRead      = "reading-case.read"
	ReadingCaseDecide    = "reading-case.decide"
	ReadingCasePermanent = "reading-case.permanent"
	ReadingEvidenceRule  = "unusual_detail_coverage"
)

type ReadingState struct {
	State      string     `json:"state"`
	CaseID     string     `json:"case_id,omitempty"`
	Until      *time.Time `json:"until,omitempty"`
	AppealPath string     `json:"appeal_path,omitempty"`
}

func (s *ReadingState) SetAppealPath() {
	if s.CaseID != "" {
		s.AppealPath = "/api/v1/reviews/me/reading-cases/" + s.CaseID + "/appeals"
	}
}

type ReadingAppeal struct {
	ID          string    `json:"id"`
	SubmittedAt time.Time `json:"submitted_at"`
	Message     string    `json:"message"`
}

type ReadingAppealReceipt struct {
	ID          string    `json:"appeal_id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

type ReadingEvidenceSummary struct {
	Window   time.Time `json:"window"`
	Signal   string    `json:"signal"`
	Coverage int       `json:"coverage"`
}

type ReadingCaseAudit struct {
	Action string    `json:"action"`
	At     time.Time `json:"at"`
	Actor  string    `json:"actor,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

type ReadingCase struct {
	ID             string                   `json:"id"`
	Revision       int64                    `json:"revision"`
	Stage          string                   `json:"stage"`
	Restriction    ReadingState             `json:"restriction"`
	CreatedAt      time.Time                `json:"created_at"`
	UpdatedAt      time.Time                `json:"updated_at"`
	AllowedActions []string                 `json:"allowed_actions"`
	Evidence       []ReadingEvidenceSummary `json:"evidence,omitempty"`
	Appeal         *ReadingAppeal           `json:"appeal,omitempty"`
	Audit          []ReadingCaseAudit       `json:"audit,omitempty"`
}

func (c ReadingCase) Actions() []string {
	if c.Stage != "resolved" {
		return []string{"lift", "uphold", "permanent"}
	}
	switch c.Restriction.State {
	case "temporary":
		return []string{"lift", "permanent"}
	case "permanent":
		return []string{"lift"}
	default:
		return []string{}
	}
}

type ReadingCasePage struct {
	Items      []ReadingCase `json:"items"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

type ReadingDecision struct {
	Action           string `json:"action"`
	ExpectedRevision int64  `json:"expected_revision"`
	Reason           string `json:"reason"`
}

// ReadingAccessRepository owns shared quota, evidence, cases, and audited writes.
type ReadingAccessRepository interface {
	CurrentReadingState(context.Context, string) (ReadingState, error)
	LastExpiredReadingCase(context.Context, string) (string, error)
	TakeReadingQuota(context.Context, string, int) (int, error)
	RecordReadingCoverage(context.Context, string, string, string) error
	RecordReadingHit(context.Context, string, string, string) (ReadingState, bool, error)
	ListReadingCases(context.Context, string, string, string, int) (ReadingCasePage, error)
	InspectReadingCase(context.Context, string, string) (ReadingCase, error)
	MakeReadingDecision(context.Context, string, string, string, ReadingDecision) (ReadingCase, error)
	SubmitReadingAppeal(context.Context, string, string, string, string) (ReadingAppealReceipt, error)
	PruneReadingAccess(context.Context, int) error
	ReadingCaseBacklog(context.Context) (int64, error)
}

type ReadingAccessSettings struct {
	RejectScript      bool
	AutoSuspend       bool
	InspectionUser    string
	PermanentReviewer string
	EvidenceKey       []byte
	EvidenceVersion   string
	PrivacyCurrent    func(context.Context) bool
}

type ReadingAccessService struct {
	repo        ReadingAccessRepository
	settings    ReadingAccessSettings
	rejected    atomic.Uint64
	limited     atomic.Uint64
	auto        atomic.Uint64
	failures    atomic.Uint64
	lastFailure atomic.Int64
}

func NewReadingAccess(repo ReadingAccessRepository, settings ReadingAccessSettings) (*ReadingAccessService, error) {
	if repo == nil || settings.AutoSuspend && (len(settings.EvidenceKey) < 32 ||
		!validID(settings.EvidenceVersion) || settings.PrivacyCurrent == nil) {
		return nil, ErrInput
	}
	settings.EvidenceKey = slices.Clone(settings.EvidenceKey)
	return &ReadingAccessService{repo: repo, settings: settings}, nil
}

type ReadingAccessResult struct {
	Restriction     ReadingState
	RetryAfter      int
	ScriptRejected  bool
	CollectCoverage bool
}

func (s *ReadingAccessService) Check(ctx context.Context, p Principal, script bool, address netip.Addr) (ReadingAccessResult, error) {
	var result ReadingAccessResult
	if p.Subject == "" {
		return result, ErrUnauthenticated
	}
	state, err := s.repo.CurrentReadingState(ctx, p.Subject)
	if err != nil {
		s.storeFailure()
		return result, err
	}
	if state.State != "clear" {
		result.Restriction = state
		return result, nil
	}
	inspection := s.settings.InspectionUser != "" && s.settings.InspectionUser == p.Subject
	if script && !inspection {
		if s.settings.RejectScript {
			s.rejected.Add(1)
			result.ScriptRejected = true
		}
		if s.collect(ctx) {
			network := ""
			if address.IsValid() && address.Zone() == "" {
				network = s.evidenceDigest("network", address.Unmap().String())
			}
			state, created, err := s.repo.RecordReadingHit(ctx, p.Subject, s.settings.EvidenceVersion, network)
			switch {
			case err != nil:
				s.storeFailure()
				if !result.ScriptRejected {
					return result, err
				}
			case state.State != "clear":
				result.Restriction = state
				if created {
					s.auto.Add(1)
				}
			}
		}
		if result.ScriptRejected || result.Restriction.State != "" {
			return result, nil
		}
	}
	limit := 240
	if inspection {
		limit = 30
	}
	result.RetryAfter, err = s.repo.TakeReadingQuota(ctx, p.Subject, limit)
	if err != nil {
		s.storeFailure()
	}
	if result.RetryAfter > 0 {
		s.limited.Add(1)
	}
	result.CollectCoverage = !inspection && !script && s.settings.AutoSuspend
	return result, err
}

func (s *ReadingAccessService) collect(ctx context.Context) bool {
	return s.settings.AutoSuspend && s.settings.PrivacyCurrent(ctx)
}

func (s *ReadingAccessService) ObserveDetail(ctx context.Context, p Principal, view View) {
	if view.Mine || !validID(view.ID) || !s.collect(ctx) {
		return
	}
	if err := s.repo.RecordReadingCoverage(ctx, p.Subject, s.settings.EvidenceVersion, s.evidenceDigest("detail", p.Subject+"\x00"+view.ID)); err != nil {
		s.storeFailure()
	}
}

func (s *ReadingAccessService) evidenceDigest(purpose, value string) string {
	mac := hmac.New(sha256.New, s.settings.EvidenceKey)
	mac.Write([]byte("reviews/reading-access/" + purpose + "\x00" + s.settings.EvidenceVersion + "\x00" + value))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *ReadingAccessService) Current(ctx context.Context, p Principal) (ReadingState, error) {
	state, err := s.repo.CurrentReadingState(ctx, p.Subject)
	if err == nil && state.State == "clear" {
		state.CaseID, err = s.repo.LastExpiredReadingCase(ctx, p.Subject)
	}
	state.SetAppealPath()
	return state, err
}

func (s *ReadingAccessService) Appeal(ctx context.Context, p Principal, id, key, message string) (ReadingAppealReceipt, error) {
	message = strings.TrimSpace(message)
	if !validID(id) || !ValidIdempotencyKey(key) || message == "" || !textOK(message, 2000) {
		return ReadingAppealReceipt{}, ErrInput
	}
	return s.repo.SubmitReadingAppeal(ctx, p.Subject, id, key, message)
}

func (s *ReadingAccessService) Prune(ctx context.Context) error {
	err := s.repo.PruneReadingAccess(ctx, 200)
	if err != nil {
		s.storeFailure()
	}
	return err
}

func (s *ReadingAccessService) storeFailure() {
	s.failures.Add(1)
	s.lastFailure.Store(time.Now().Unix())
}

type ReadingAccessMetrics struct {
	ScriptRejected, RateLimited, Automatic, StoreFailures uint64
	OpenCases                                             int64
	Attention                                             bool
}

func (s *ReadingAccessService) Metrics(ctx context.Context) (ReadingAccessMetrics, error) {
	open, err := s.repo.ReadingCaseBacklog(ctx)
	lastFailure := time.Unix(s.lastFailure.Load(), 0)
	return ReadingAccessMetrics{
		ScriptRejected: s.rejected.Load(), RateLimited: s.limited.Load(), Automatic: s.auto.Load(),
		StoreFailures: s.failures.Load(), OpenCases: open,
		Attention: open >= 20 || time.Since(lastFailure) < 20*time.Minute || s.settings.AutoSuspend && !s.collect(ctx),
	}, err
}

// CommunityReadAdmission gives the HTTP guard the current community scope and
// keeps that same grant available to the authorized read for this request.
func (s *Service) CommunityReadAdmission(ctx context.Context, p Principal) (context.Context, error) {
	school, err := s.contentScope(ctx, p, "")
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, readingAdmissionKey{}, readingAdmission{s, p, school}), nil
}

type readingAdmissionKey struct{}
type readingAdmission struct {
	service *Service
	p       Principal
	school  string
}

func (s *Service) ListReadingCases(ctx context.Context, a *ReadingAccessService, p Principal, stage, after string, limit int) (ReadingCasePage, error) {
	if stage != "open" && stage != "resolved" || after != "" && !validID(after) || limit < 1 || limit > 100 {
		return ReadingCasePage{}, ErrInput
	}
	if _, err := s.authorize(ctx, p, ReadingCaseRead, ""); err != nil {
		return ReadingCasePage{}, err
	}
	page, err := a.repo.ListReadingCases(ctx, p.Subject, stage, after, limit)
	for i := range page.Items {
		page.Items[i].AllowedActions = []string{}
	}
	return page, err
}

func (s *Service) InspectReadingCase(ctx context.Context, a *ReadingAccessService, p Principal, id string) (ReadingCase, error) {
	if !validID(id) {
		return ReadingCase{}, ErrInput
	}
	if _, err := s.authorize(ctx, p, ReadingCaseRead, ""); err != nil {
		return ReadingCase{}, err
	}
	return a.repo.InspectReadingCase(ctx, p.Subject, id)
}

func (s *Service) MakeReadingDecision(ctx context.Context, a *ReadingAccessService, p Principal, id, key string, in ReadingDecision) (ReadingCase, error) {
	in.Reason = strings.TrimSpace(in.Reason)
	if !validID(id) || !ValidIdempotencyKey(key) || in.ExpectedRevision < 1 || in.Reason == "" || !textOK(in.Reason, 1000) ||
		!slices.Contains([]string{"lift", "uphold", "permanent"}, in.Action) {
		return ReadingCase{}, ErrInput
	}
	for _, capability := range []string{ReadingCaseRead, ReadingCaseDecide} {
		if _, err := s.authorize(ctx, p, capability, ""); err != nil {
			return ReadingCase{}, err
		}
	}
	if in.Action == "permanent" {
		if a.settings.PermanentReviewer != p.Subject {
			return ReadingCase{}, ErrForbidden
		}
		if _, err := s.authorize(ctx, p, ReadingCasePermanent, ""); err != nil {
			return ReadingCase{}, err
		}
	}
	return a.repo.MakeReadingDecision(ctx, p.Subject, id, key, in)
}

func (s *Service) ReadingCaseActions(ctx context.Context, a *ReadingAccessService, p Principal, c *ReadingCase) error {
	c.AllowedActions = []string{}
	if _, err := s.authorize(ctx, p, ReadingCaseDecide, ""); err != nil {
		if errors.Is(err, ErrForbidden) {
			return nil
		}
		return err
	}
	for _, action := range c.Actions() {
		if action == "permanent" {
			if a.settings.PermanentReviewer != p.Subject {
				continue
			}
			if _, err := s.authorize(ctx, p, ReadingCasePermanent, ""); err != nil {
				if errors.Is(err, ErrForbidden) {
					continue
				}
				return err
			}
		}
		c.AllowedActions = append(c.AllowedActions, action)
	}
	return nil
}
