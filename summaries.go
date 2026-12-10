package reviews

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/StuHelper/stuhelper-platform/transport"
)

// RecommendationPolicy contains the accepted product defaults. The five input dimensions
// and the existing equal-course teacher statistic remain unchanged.
type RecommendationPolicy struct {
	Status                string  `json:"status"`
	MinimumSamples        int     `json:"minimum_samples"`
	StronglyRecommendedAt float64 `json:"strongly_recommended_at"`
	RecommendedAt         float64 `json:"recommended_at"`
	AverageAt             float64 `json:"average_at"`
}

func DefaultRecommendationPolicy() RecommendationPolicy {
	return RecommendationPolicy{"Accepted", 3, 4.5, 3.5, 2.5}
}

func (p RecommendationPolicy) valid() bool {
	return p.Status == "Accepted" && p.MinimumSamples >= 1 && p.MinimumSamples <= 1000 &&
		p.AverageAt >= 1 && p.AverageAt < p.RecommendedAt && p.RecommendedAt < p.StronglyRecommendedAt && p.StronglyRecommendedAt <= 5
}

func (p RecommendationPolicy) Validate() error {
	if !p.valid() {
		return ErrInput
	}
	return nil
}

func (p RecommendationPolicy) level(mean float64, samples int) string {
	if samples < p.MinimumSamples {
		return "unrated"
	}
	switch {
	case mean >= p.StronglyRecommendedAt:
		return "strongly_recommended"
	case mean >= p.RecommendedAt:
		return "recommended"
	case mean >= p.AverageAt:
		return "average"
	default:
		return "not_recommended"
	}
}

type RatingDistribution struct {
	Samples int    `json:"samples"`
	Weights [5]int `json:"weights"`
}
type TermSummary struct {
	TermOrderKey   int     `json:"term_order_key"`
	TermID         string  `json:"term_id"`
	TermName       string  `json:"term_name"`
	ReviewCount    int     `json:"review_count"`
	Dimensions     [5]Band `json:"dimensions"`
	Recommendation string  `json:"recommendation"`
}
type AssessmentMethodCount struct {
	Method AssessmentMethod `json:"method"`
	Count  int              `json:"count"`
}

type ReviewSummary struct {
	AssessmentMethods []AssessmentMethodCount `json:"assessment_methods,omitempty"`
	TargetID          string                  `json:"target_id"`
	Kind              string                  `json:"kind"`
	ReviewCount       int                     `json:"review_count"`
	Dimensions        [5]Band                 `json:"dimensions"`
	Recommendation    string                  `json:"recommendation"`
	Distribution      []RatingDistribution    `json:"distribution,omitempty"`
	Terms             []TermSummary           `json:"terms,omitempty"`
}
type ReviewSummaries struct {
	Items       []ReviewSummary      `json:"items"`
	Policy      RecommendationPolicy `json:"policy"`
	GeneratedAt time.Time            `json:"generated_at"`
}

// SummaryAggregate is already aggregated by the owning repository. No author,
// review body or enrollment evidence crosses this read boundary.
type SummaryAggregate struct {
	TargetID, CourseID, TermID string
	ReviewCount                int64
	LatestAt                   time.Time
	Sums, Counts               [5]int64
	Histogram                  [5][5]int64
	Assessments                [len(assessmentMethods)]int64
}

var emptySummaryEpoch = time.Date(2023, 9, 1, 0, 0, 0, 0, time.UTC)

// SummaryStamp captures the exact MVCC-visible set of published course reviews
// matching a prepared SummaryQuery, immune to out-of-order concurrent commits.
type SummaryStamp struct {
	Count       int64
	RevisionSum int64
	Digest      int64
}

type SummaryStampTransaction interface {
	SummaryStamp(SummaryQuery) (SummaryStamp, error)
}

type SummarySnapshotReader interface {
	SummaryAggregatesWithStamp(context.Context, SummaryQuery) ([]SummaryAggregate, SummaryStamp, error)
	SummaryReferenceIDsWithStamp(context.Context, SummaryQuery) ([]SummaryReferenceIDs, SummaryStamp, error)
}

type staleSummarySnapshot struct {
	rows     []SummaryAggregate
	termRefs map[string]SummaryReference
}

func (*staleSummarySnapshot) Error() string { return "summary snapshot changed" }

type SummaryReference struct {
	TermOrderKey                          int
	ID, CanonicalID, SchoolID, Kind, Name string
	Inactive                              bool
}
type SummaryCatalog interface {
	SummaryTargets(context.Context, string, []string) (map[string]SummaryReference, error)
	SummaryAliases(context.Context, string, string) (map[string]string, error)
}
type SummaryReferenceIDs struct{ Course, Term string }

type SummaryTransaction interface {
	SummaryAggregates(SummaryQuery) ([]SummaryAggregate, error)
	SummaryReferenceIDs(SummaryQuery) ([]SummaryReferenceIDs, error)
	OwnReviewOverview(string, time.Time) (OwnOverview, error)
	PendingReviewCourses(string, []PendingCourse, map[string]string, map[string]string, time.Time) (PendingCourses, error)
}

type SummaryQuery struct {
	Kind, SchoolID                            string
	Targets, ExpandedTargets                  []string
	Charts                                    bool
	Now                                       time.Time
	From, Until                               *time.Time
	CourseAliases, TargetAliases, TermAliases map[string]string
	AssessmentMethods                         []AssessmentMethod
}

func (s *Service) summaryStamp(ctx context.Context, query SummaryQuery) (SummaryStamp, bool, error) {
	var stamp SummaryStamp
	supported := false
	err := s.Repo.Transaction(ctx, func(tx Transaction) error {
		port, ok := tx.(SummaryStampTransaction)
		if !ok {
			return nil
		}
		supported = true
		var e error
		stamp, e = port.SummaryStamp(query)
		return e
	})
	return stamp, supported, err
}

func validSummaryKind(kind string) bool { return kind == "course" || kind == "teacher" }
func (s *Service) ReadSummaries(ctx context.Context, p Principal, kind string, ids []string, charts bool) (ReviewSummaries, error) {
	out := ReviewSummaries{Items: []ReviewSummary{}, GeneratedAt: emptySummaryEpoch}
	school, err := s.contentScope(ctx, p, "")
	if err != nil {
		return out, err
	}
	if !validSummaryKind(kind) || len(ids) < 1 || len(ids) > 100 {
		return out, ErrInput
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	for _, id := range ids {
		if !validID(id) {
			return out, ErrInput
		}
	}
	catalog, ok := s.Catalog.(SummaryCatalog)
	if !ok {
		return out, ErrUnavailable
	}
	targets, err := s.catalogSummaryTargets(ctx, catalog, kind, ids)
	if err != nil {
		return out, err
	}
	canonical := []string{}
	for _, id := range ids {
		ref, ok := targets[id]
		if !ok || ref.Inactive {
			return out, ErrNotFound
		}
		if ref.SchoolID != school {
			return out, ErrForbidden
		}
		if ref.Kind != kind || ref.ID != id {
			return out, ErrInput
		}
		if ref.CanonicalID != "" {
			id = ref.CanonicalID
		}
		canonical = append(canonical, id)
	}
	slices.Sort(canonical)
	canonical = slices.Compact(canonical)
	out.Policy, _, err = s.CurrentRecommendationPolicy(ctx)
	if err != nil {
		return out, err
	}
	metrics, generatedAt, err := s.summaryMetricsWithTime(ctx, kind, school, canonical, charts, out.Policy)
	if err != nil {
		return out, err
	}
	if !generatedAt.IsZero() {
		out.GeneratedAt = generatedAt.UTC()
	}
	byID := map[string]ReviewSummary{}
	for _, metric := range metrics {
		byID[metric.TargetID] = metric
	}
	for _, id := range canonical {
		v, ok := byID[id]
		if !ok {
			v = ReviewSummary{TargetID: id, Kind: kind, Recommendation: "unrated"}
			if charts {
				v.Distribution = make([]RatingDistribution, 5)
				v.Terms = []TermSummary{}
			}
		}
		out.Items = append(out.Items, v)
	}
	return out, nil
}

// ReadSummariesConditional authorizes the caller live, resolves the current
// summary stamp, and returns an ETag revision plus a lazy pre-encoded L3 cache
// loader so HTTP 304 responses perform zero detail aggregation or JSON encoding.
func (s *Service) ReadSummariesConditional(ctx context.Context, p Principal, kind string, ids []string, charts bool) (string, func() (transport.EncodedPayload, error), error) {
	school, err := s.contentScope(ctx, p, "")
	if err != nil {
		return "", nil, err
	}
	if !validSummaryKind(kind) || len(ids) < 1 || len(ids) > 100 {
		return "", nil, ErrInput
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	for _, id := range ids {
		if !validID(id) {
			return "", nil, ErrInput
		}
	}
	catalog, ok := s.Catalog.(SummaryCatalog)
	if !ok {
		return "", nil, ErrUnavailable
	}
	targets, err := s.catalogSummaryTargets(ctx, catalog, kind, ids)
	if err != nil {
		return "", nil, err
	}
	canonical := []string{}
	for _, id := range ids {
		ref, ok := targets[id]
		if !ok || ref.Inactive {
			return "", nil, ErrNotFound
		}
		if ref.SchoolID != school {
			return "", nil, ErrForbidden
		}
		if ref.Kind != kind || ref.ID != id {
			return "", nil, ErrInput
		}
		if ref.CanonicalID != "" {
			id = ref.CanonicalID
		}
		canonical = append(canonical, id)
	}
	slices.Sort(canonical)
	canonical = slices.Compact(canonical)
	policy, _, err := s.CurrentRecommendationPolicy(ctx)
	if err != nil {
		return "", nil, err
	}
	targetAliases, err := s.summaryTargetAliases(ctx, catalog, school, kind, canonical)
	if err != nil {
		return "", nil, err
	}
	expanded := append(slices.Clone(canonical), slices.Collect(maps.Keys(targetAliases))...)
	slices.Sort(expanded)
	expanded = slices.Compact(expanded)
	query := SummaryQuery{
		Kind:            kind,
		SchoolID:        school,
		Targets:         canonical,
		ExpandedTargets: expanded,
		Charts:          charts,
		TargetAliases:   targetAliases,
		Now:             s.now(),
	}
	if kind == "course" {
		query.AssessmentMethods = assessmentMethods[:]
		query.CourseAliases = targetAliases
	}
	stamp, revOK, termMeta, termRefs, err := s.resolveSummarySnapshot(ctx, catalog, &query)
	if err != nil {
		return "", nil, err
	}
	if !revOK {
		v, err := s.ReadSummaries(ctx, p, kind, ids, charts)
		if err != nil {
			return "", nil, err
		}
		rev := hash([]any{kind, school, canonical, charts, policy, v.GeneratedAt.UnixNano(), len(v.Items), termMeta})
		payload, err := transport.EncodeJSONPayload(rev, v)
		if err != nil {
			return "", nil, ErrUnavailable
		}
		return rev, func() (transport.EncodedPayload, error) { return payload, nil }, nil
	}
	formatETag := func(st SummaryStamp, q SummaryQuery, tm []summaryTermMeta) string {
		return fmt.Sprintf("sum:%s:%d:%d:%d:%s",
			kind, st.Count, st.RevisionSum, st.Digest,
			hash([]any{school, canonical, charts, policy, targetAliases, q.CourseAliases, q.TermAliases, tm})[:16],
		)
	}
	etagRev := formatETag(stamp, query, termMeta)
	load := func() (transport.EncodedPayload, error) {
		build := func(loadCtx context.Context) (transport.EncodedPayload, error) {
			var rows []SummaryAggregate
			finalQuery := query
			finalStamp := stamp
			finalTermMeta := termMeta
			finalTermRefs := termRefs
			changed := false
			if snapshotReader, ok := s.Repo.(SummarySnapshotReader); ok {
				var loadErr error
				rows, finalQuery, finalStamp, finalTermMeta, finalTermRefs, changed, loadErr = s.loadConsistentSummaryRows(
					loadCtx, catalog, snapshotReader, query, stamp, termMeta, termRefs,
				)
				if loadErr != nil {
					return transport.EncodedPayload{}, loadErr
				}
			} else {
				txErr := s.Repo.Transaction(loadCtx, func(tx Transaction) error {
					reader, ok := tx.(SummaryTransaction)
					if !ok {
						return ErrUnavailable
					}
					var err error
					rows, err = reader.SummaryAggregates(query)
					return err
				})
				if txErr != nil {
					return transport.EncodedPayload{}, txErr
				}
			}
			latest := emptySummaryEpoch
			for _, row := range rows {
				if row.LatestAt.After(latest) {
					latest = row.LatestAt.UTC()
				}
			}
			metrics, err := s.foldSummariesWithTermRefs(loadCtx, catalog, kind, school, rows, charts, policy, finalTermRefs)
			if err != nil {
				return transport.EncodedPayload{}, err
			}
			out := ReviewSummaries{
				GeneratedAt: emptySummaryEpoch,
				Policy:      policy,
				Items:       make([]ReviewSummary, 0, len(canonical)),
			}
			if !latest.IsZero() {
				out.GeneratedAt = latest.UTC()
			}
			byID := map[string]ReviewSummary{}
			for _, metric := range metrics {
				byID[metric.TargetID] = metric
			}
			for _, id := range canonical {
				v, ok := byID[id]
				if !ok {
					v = ReviewSummary{TargetID: id, Kind: kind, Recommendation: "unrated"}
					if charts {
						v.Distribution = make([]RatingDistribution, 5)
						v.Terms = []TermSummary{}
					}
				}
				out.Items = append(out.Items, v)
			}
			if changed {
				freshETag := formatETag(finalStamp, finalQuery, finalTermMeta)
				payload, err := transport.EncodeJSONPayload(freshETag, out)
				if err != nil {
					return transport.EncodedPayload{}, ErrUnavailable
				}
				return transport.EncodedPayload{}, &staleSummaryPayload{payload: payload}
			}
			payload, err := transport.EncodeJSONPayload(etagRev, out)
			if err != nil {
				return transport.EncodedPayload{}, ErrUnavailable
			}
			return payload, nil
		}
		if s.summaryPayloadCache == nil {
			payload, err := build(ctx)
			var stale *staleSummaryPayload
			if errors.As(err, &stale) {
				return stale.payload, nil
			}
			return payload, err
		}
		payload, err := s.summaryPayloadCache.Get(ctx, etagRev, build)
		if err != nil {
			var stale *staleSummaryPayload
			if errors.As(err, &stale) {
				return stale.payload, nil
			}
			return transport.EncodedPayload{}, err
		}
		return payload, nil
	}
	return etagRev, load, nil
}

// CheckDirectoryAccess applies the current read rule before returning cached aggregate counts.
func (s *Service) CheckDirectoryAccess(ctx context.Context, p Principal, school string) error {
	_, err := s.contentScope(ctx, p, school)
	return err
}

// DirectoryMetrics reads all nonzero review aggregates for one currently
// authorized school in one query, bounded at 100000 course/target groups. This
// supports sorting an entire catalog without an N+1 read for each visible row.
func (s *Service) DirectoryMetrics(ctx context.Context, p Principal, kind, school string) ([]ReviewSummary, error) {
	return s.directoryMetrics(ctx, p, kind, school, nil)
}

// DirectoryMetricsWithPolicy keeps the summaries on the directory page's ranking revision.
func (s *Service) DirectoryMetricsWithPolicy(ctx context.Context, p Principal, kind, school string, policy RecommendationPolicy) ([]ReviewSummary, error) {
	return s.directoryMetrics(ctx, p, kind, school, &policy)
}

func (s *Service) directoryMetrics(ctx context.Context, p Principal, kind, school string, fixed *RecommendationPolicy) ([]ReviewSummary, error) {
	if !validSummaryKind(kind) {
		return nil, ErrInput
	}
	scope, err := s.contentScope(ctx, p, school)
	if err != nil {
		return nil, err
	}
	if fixed == nil {
		policy, _, err := s.CurrentRecommendationPolicy(ctx)
		if err != nil {
			return nil, err
		}
		fixed = &policy
	}
	if !fixed.valid() {
		return nil, ErrUnavailable
	}
	return s.summaryMetrics(ctx, kind, scope, nil, false, *fixed)
}

func (s *Service) summaryMetrics(ctx context.Context, kind, school string, targets []string, charts bool, policy RecommendationPolicy) ([]ReviewSummary, error) {
	items, _, err := s.summaryMetricsWithTime(ctx, kind, school, targets, charts, policy)
	return items, err
}

func (s *Service) summaryMetricsWithTime(ctx context.Context, kind, school string, targets []string, charts bool, policy RecommendationPolicy) ([]ReviewSummary, time.Time, error) {
	port, ok := s.Catalog.(SummaryCatalog)
	if !ok {
		return nil, time.Time{}, ErrUnavailable
	}
	query := SummaryQuery{Kind: kind, SchoolID: school, Targets: targets, Charts: charts, Now: s.now()}
	if kind == "course" && len(targets) > 0 {
		query.AssessmentMethods = assessmentMethods[:]
	}
	rows, termRefs, err := s.readSummaryRowsWithTermRefs(ctx, port, query)
	if err != nil {
		return nil, time.Time{}, err
	}
	latest := emptySummaryEpoch
	for _, row := range rows {
		if row.LatestAt.After(latest) {
			latest = row.LatestAt.UTC()
		}
	}
	items, err := s.foldSummariesWithTermRefs(ctx, port, kind, school, rows, charts, policy, termRefs)
	return items, latest, err
}

func (s *Service) readSummaryRows(ctx context.Context, port SummaryCatalog, query SummaryQuery) ([]SummaryAggregate, error) {
	rows, _, err := s.readSummaryRowsWithTermRefs(ctx, port, query)
	return rows, err
}

func (s *Service) readSummaryRowsWithTermRefs(ctx context.Context, port SummaryCatalog, query SummaryQuery) ([]SummaryAggregate, map[string]SummaryReference, error) {
	kind, school, targets := query.Kind, query.SchoolID, query.Targets
	var err error
	var stamp SummaryStamp
	var revOK bool
	var termMeta []summaryTermMeta
	var termRefs map[string]SummaryReference
	if len(targets) > 0 {
		query.TargetAliases, err = s.summaryTargetAliases(ctx, port, school, kind, targets)
		if err != nil {
			return nil, nil, err
		}
		query.ExpandedTargets = append(slices.Clone(targets), slices.Collect(maps.Keys(query.TargetAliases))...)
		slices.Sort(query.ExpandedTargets)
		query.ExpandedTargets = slices.Compact(query.ExpandedTargets)
		if kind == "course" {
			query.CourseAliases = query.TargetAliases
		}
		stamp, revOK, termMeta, termRefs, err = s.resolveSummarySnapshot(ctx, port, &query)
		if err != nil {
			return nil, nil, err
		}
	} else {
		query.CourseAliases, err = s.catalogSummaryAliases(ctx, port, school, "course")
		if err != nil {
			return nil, nil, err
		}
		query.TargetAliases = query.CourseAliases
		if kind == "teacher" {
			query.TargetAliases, err = s.catalogSummaryAliases(ctx, port, school, "teacher")
			if err != nil {
				return nil, nil, err
			}
		}
		if query.Charts {
			query.TermAliases, err = s.catalogSummaryAliases(ctx, port, school, "term")
			if err != nil {
				return nil, nil, err
			}
		}
	}
	loadRows := func(loadCtx context.Context) ([]SummaryAggregate, error) {
		var rows []SummaryAggregate
		err := s.Repo.Transaction(loadCtx, func(tx Transaction) error {
			reader, ok := tx.(SummaryTransaction)
			if !ok {
				return ErrUnavailable
			}
			var err error
			rows, err = reader.SummaryAggregates(query)
			return err
		})
		return rows, err
	}
	if len(targets) > 0 {
		if snapshotReader, ok := s.Repo.(SummarySnapshotReader); ok && revOK {
			if s.summaryCache != nil {
				cacheKey := hash([]any{
					query.Kind, query.SchoolID, query.Targets, query.ExpandedTargets, query.Charts,
					query.AssessmentMethods, query.CourseAliases, query.TargetAliases, query.TermAliases, stamp,
				})
				cached, err := s.summaryCache.Get(ctx, cacheKey, func(loadCtx context.Context) ([]SummaryAggregate, error) {
					rows, _, _, _, freshRefs, changed, loadErr := s.loadConsistentSummaryRows(
						loadCtx, port, snapshotReader, query, stamp, termMeta, termRefs,
					)
					if loadErr != nil {
						return nil, loadErr
					}
					if changed {
						// Return snapshot-consistent rows without poisoning the cache under the stale stamp key.
						return nil, &staleSummarySnapshot{rows: rows, termRefs: freshRefs}
					}
					return rows, nil
				})
				if err != nil {
					var stale *staleSummarySnapshot
					if errors.As(err, &stale) {
						return slices.Clone(stale.rows), stale.termRefs, nil
					}
					return nil, nil, err
				}
				return slices.Clone(cached), termRefs, nil
			}
			rows, _, _, _, finalRefs, _, err := s.loadConsistentSummaryRows(
				ctx, port, snapshotReader, query, stamp, termMeta, termRefs,
			)
			if err != nil {
				return nil, nil, err
			}
			return rows, finalRefs, nil
		}
	}
	rows, err := loadRows(ctx)
	return rows, termRefs, err
}

func (s *Service) summaryTargetAliases(ctx context.Context, port SummaryCatalog, school, kind string, targets []string) (map[string]string, error) {
	out := map[string]string{}
	if batch, ok := s.Catalog.(interface {
		SummaryTargetAliases(context.Context, string, string, []string) (map[string][]string, error)
	}); ok && len(targets) > 1 {
		callCtx, cancel := s.externalCtx(ctx)
		defer cancel()
		groups, err := batch.SummaryTargetAliases(callCtx, school, kind, targets)
		if err != nil {
			return nil, wrapExternalErr(ctx, err)
		}
		if len(groups) != len(targets) {
			return nil, ErrUnavailable
		}
		for _, canonical := range targets {
			ids := groups[canonical]
			if len(ids) < 1 || len(ids) > 1000 || !slices.Contains(ids, canonical) {
				return nil, ErrUnavailable
			}
			for _, id := range ids {
				if !validID(id) {
					return nil, ErrUnavailable
				}
				if id == canonical {
					continue
				}
				if prev := out[id]; prev != "" && prev != canonical {
					return nil, ErrUnavailable
				}
				out[id] = canonical
			}
		}
		return out, nil
	}
	if _, ok := s.Catalog.(ReferenceCatalog); ok {
		for _, canonical := range targets {
			ids, err := s.equivalentIDs(ctx, kind, canonical)
			if err != nil {
				return nil, err
			}
			for _, id := range ids {
				if id != canonical {
					out[id] = canonical
				}
			}
		}
		return out, nil
	}
	if port == nil {
		return out, nil
	}
	// Keep only aliases that belong to the requested targets.
	aliases, err := s.catalogSummaryAliases(ctx, port, school, kind)
	if err != nil {
		return nil, err
	}
	for alias, canonical := range aliases {
		if _, found := slices.BinarySearch(targets, canonical); found && validID(alias) {
			out[alias] = canonical
		}
	}
	return out, nil
}

type staleSummaryPayload struct {
	payload transport.EncodedPayload
}

func (e *staleSummaryPayload) Error() string { return "stale summary payload" }

type summaryTermMeta struct {
	ID           string
	Name         string
	TermOrderKey int
}

func (s *Service) resolveSummarySnapshot(ctx context.Context, port SummaryCatalog, q *SummaryQuery) (SummaryStamp, bool, []summaryTermMeta, map[string]SummaryReference, error) {
	if sr, ok := s.Repo.(SummarySnapshotReader); ok {
		refs, stamp, err := sr.SummaryReferenceIDsWithStamp(ctx, *q)
		if err != nil {
			return SummaryStamp{}, false, nil, nil, err
		}
		termMeta, termRefs, err := s.resolveSummaryAliasesFromRefs(ctx, port, q, refs)
		if err != nil {
			return SummaryStamp{}, false, nil, nil, err
		}
		return stamp, true, termMeta, termRefs, nil
	}
	termMeta, termRefs, err := s.resolveSummaryReferencesWithTermMeta(ctx, port, q)
	if err != nil {
		return SummaryStamp{}, false, nil, nil, err
	}
	stamp, revOK, err := s.summaryStamp(ctx, *q)
	if err != nil {
		return SummaryStamp{}, false, nil, nil, err
	}
	return stamp, revOK, termMeta, termRefs, nil
}

func (s *Service) loadConsistentSummaryRows(
	ctx context.Context,
	port SummaryCatalog,
	sr SummarySnapshotReader,
	initialQuery SummaryQuery,
	initialStamp SummaryStamp,
	initialTermMeta []summaryTermMeta,
	initialTermRefs map[string]SummaryReference,
) ([]SummaryAggregate, SummaryQuery, SummaryStamp, []summaryTermMeta, map[string]SummaryReference, bool, error) {
	rows, actualStamp, err := sr.SummaryAggregatesWithStamp(ctx, initialQuery)
	if err != nil {
		return nil, SummaryQuery{}, SummaryStamp{}, nil, nil, false, err
	}
	if actualStamp == initialStamp {
		return rows, initialQuery, actualStamp, initialTermMeta, initialTermRefs, false, nil
	}
	const maxSnapshotRetries = 5
	for range maxSnapshotRetries {
		freshQuery := initialQuery
		if freshQuery.Kind == "teacher" {
			freshQuery.CourseAliases = nil
		}
		freshQuery.TermAliases = nil
		refStamp, _, freshMeta, freshRefs, err := s.resolveSummarySnapshot(ctx, port, &freshQuery)
		if err != nil {
			return nil, SummaryQuery{}, SummaryStamp{}, nil, nil, false, err
		}
		freshRows, aggStamp, err := sr.SummaryAggregatesWithStamp(ctx, freshQuery)
		if err != nil {
			return nil, SummaryQuery{}, SummaryStamp{}, nil, nil, false, err
		}
		if aggStamp == refStamp {
			return freshRows, freshQuery, aggStamp, freshMeta, freshRefs, true, nil
		}
	}
	return nil, SummaryQuery{}, SummaryStamp{}, nil, nil, false, ErrUnavailable
}

func (s *Service) resolveSummaryReferencesWithTermMeta(ctx context.Context, port SummaryCatalog, q *SummaryQuery) ([]summaryTermMeta, map[string]SummaryReference, error) {
	if q.Kind != "teacher" && !q.Charts {
		return nil, nil, nil
	}
	var refs []SummaryReferenceIDs
	err := s.Repo.Transaction(ctx, func(tx Transaction) error {
		reader, ok := tx.(SummaryTransaction)
		if !ok {
			return ErrUnavailable
		}
		var err error
		refs, err = reader.SummaryReferenceIDs(*q)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return s.resolveSummaryAliasesFromRefs(ctx, port, q, refs)
}

func (s *Service) resolveSummaryAliasesFromRefs(ctx context.Context, port SummaryCatalog, q *SummaryQuery, refs []SummaryReferenceIDs) ([]summaryTermMeta, map[string]SummaryReference, error) {
	if q.Kind != "teacher" && !q.Charts {
		return nil, nil, nil
	}
	var err error
	courses, terms := map[string]bool{}, map[string]bool{}
	for _, ref := range refs {
		if ref.Course != "" {
			courses[ref.Course] = true
		}
		if ref.Term != "" {
			terms[ref.Term] = true
		}
	}
	if port != nil {
		if q.Kind == "teacher" {
			if q.CourseAliases, err = s.scopedSummaryAliases(ctx, port, q.SchoolID, "course", courses); err != nil {
				return nil, nil, err
			}
		}
		termRefs, termAliases, err := s.scopedSummaryRefs(ctx, port, q.SchoolID, "term", terms)
		if err != nil {
			return nil, nil, err
		}
		q.TermAliases = termAliases
		if !q.Charts || len(terms) == 0 {
			return nil, termRefs, nil
		}
		canonicalTerms := make([]string, 0, len(terms))
		for id := range terms {
			if canon, ok := termAliases[id]; ok {
				canonicalTerms = append(canonicalTerms, canon)
			} else {
				canonicalTerms = append(canonicalTerms, id)
			}
		}
		slices.Sort(canonicalTerms)
		canonicalTerms = slices.Compact(canonicalTerms)
		if len(canonicalTerms) > 100 {
			return nil, nil, ErrUnavailable
		}
		missing := []string{}
		for _, id := range canonicalTerms {
			if _, ok := termRefs[id]; !ok {
				missing = append(missing, id)
			}
		}
		if len(missing) > 0 {
			extra, err := s.catalogSummaryTargets(ctx, port, "term", missing)
			if err != nil {
				return nil, nil, err
			}
			for id, ref := range extra {
				termRefs[id] = ref
			}
		}
		resolved := make(map[string]SummaryReference, len(canonicalTerms))
		meta := make([]summaryTermMeta, 0, len(canonicalTerms))
		for _, id := range canonicalTerms {
			ref := termRefs[id]
			resolved[id] = ref
			name := ""
			if ref.Kind == "term" && ref.SchoolID == q.SchoolID {
				name = ref.Name
			}
			meta = append(meta, summaryTermMeta{
				ID:           id,
				Name:         name,
				TermOrderKey: ref.TermOrderKey,
			})
		}
		return meta, resolved, nil
	}
	if catalog, ok := s.Catalog.(ReferenceCatalog); ok && len(courses) > 0 {
		ids := slices.Sorted(maps.Keys(courses))
		q.CourseAliases, err = s.catalogCanonicalCourses(ctx, catalog, ids)
	}
	return nil, nil, err
}

// Unknown historical references retain their original keys. Only send the
// distinct, already scoped course and term IDs to the catalog.
func (s *Service) scopedSummaryAliases(ctx context.Context, port SummaryCatalog, school, kind string, ids map[string]bool) (map[string]string, error) {
	_, aliases, err := s.scopedSummaryRefs(ctx, port, school, kind, ids)
	return aliases, err
}

func (s *Service) scopedSummaryRefs(ctx context.Context, port SummaryCatalog, school, kind string, ids map[string]bool) (map[string]SummaryReference, map[string]string, error) {
	outRefs := map[string]SummaryReference{}
	aliases := map[string]string{}
	for batch := range slices.Chunk(slices.Sorted(maps.Keys(ids)), 100) {
		refs, err := s.catalogSummaryTargets(ctx, port, kind, batch)
		if err != nil {
			return nil, nil, err
		}
		for _, id := range batch {
			ref, ok := refs[id]
			if !ok {
				continue
			}
			if ref.ID != id || ref.Kind != kind || ref.SchoolID != school || ref.CanonicalID != "" && !validID(ref.CanonicalID) {
				return nil, nil, ErrUnavailable
			}
			outRefs[id] = ref
			if ref.CanonicalID != "" && ref.CanonicalID != id {
				aliases[id] = ref.CanonicalID
			}
		}
	}
	return outRefs, aliases, nil
}

type summaryAccumulator struct {
	courses map[string]SummaryAggregate
	terms   map[string]map[string]SummaryAggregate
}

func summarizeCourses(courses iter.Seq[SummaryAggregate], charts bool, policy RecommendationPolicy) ReviewSummary {
	out := ReviewSummary{Recommendation: "unrated"}
	var means [5]float64
	var histogram [5][5]int64
	var assessments [len(assessmentMethods)]int64
	for course := range courses {
		out.ReviewCount += int(course.ReviewCount)
		for i, count := range course.Assessments {
			assessments[i] += count
		}
		for dimension := range 5 {
			if course.Counts[dimension] > 0 {
				means[dimension] += float64(course.Sums[dimension]) / float64(course.Counts[dimension])
				out.Dimensions[dimension].Courses++
				out.Dimensions[dimension].Samples += int(course.Counts[dimension])
			}
			if charts {
				for level := range 5 {
					histogram[dimension][level] += course.Histogram[dimension][level]
				}
			}
		}
	}
	for i, count := range assessments {
		if count > 0 {
			out.AssessmentMethods = append(out.AssessmentMethods, AssessmentMethodCount{assessmentMethods[i], int(count)})
		}
	}
	if charts {
		out.Distribution = make([]RatingDistribution, 5)
	}
	for dimension := range 5 {
		band := &out.Dimensions[dimension]
		if charts {
			out.Distribution[dimension].Samples = band.Samples
		}
		if band.Courses > 0 {
			means[dimension] /= float64(band.Courses)
		}
		if band.Samples >= policy.MinimumSamples {
			band.setMean(means[dimension])
			if charts {
				maxCount := slices.Max(histogram[dimension][:])
				if maxCount > 0 {
					for level := range 5 {
						out.Distribution[dimension].Weights[level] = int(math.Round(20 * float64(histogram[dimension][level]) / float64(maxCount)))
					}
				}
			}
		}
	}
	out.Recommendation = policy.level(means[0], out.Dimensions[0].Samples)
	return out
}

func (s *Service) foldSummaries(ctx context.Context, catalog SummaryCatalog, kind, school string, rows []SummaryAggregate, charts bool, policy RecommendationPolicy) ([]ReviewSummary, error) {
	return s.foldSummariesWithTermRefs(ctx, catalog, kind, school, rows, charts, policy, nil)
}

func (s *Service) foldSummariesWithTermRefs(ctx context.Context, catalog SummaryCatalog, kind, school string, rows []SummaryAggregate, charts bool, policy RecommendationPolicy, preloadedTermRefs map[string]SummaryReference) ([]ReviewSummary, error) {
	if !charts {
		// Repository groups by canonical target/course with an empty term, so
		// each row is one course's complete aggregate. Group contiguous targets
		// without allocating per-target maps or unused chart distributions.
		slices.SortFunc(rows, func(a, b SummaryAggregate) int { return strings.Compare(a.TargetID, b.TargetID) })
		out := make([]ReviewSummary, 0, len(rows))
		for start := 0; start < len(rows); {
			end := start + 1
			for end < len(rows) && rows[end].TargetID == rows[start].TargetID {
				end++
			}
			summary := summarizeCourses(slices.Values(rows[start:end]), false, policy)
			summary.TargetID, summary.Kind = rows[start].TargetID, kind
			out = append(out, summary)
			start = end
		}
		return out, nil
	}
	grouped := map[string]*summaryAccumulator{}
	termIDs := []string{}
	for _, row := range rows {
		group := grouped[row.TargetID]
		if group == nil {
			group = &summaryAccumulator{courses: map[string]SummaryAggregate{}, terms: map[string]map[string]SummaryAggregate{}}
			grouped[row.TargetID] = group
		}
		if row.TermID == "" {
			group.courses[row.CourseID] = row
		} else {
			if group.terms[row.TermID] == nil {
				group.terms[row.TermID] = map[string]SummaryAggregate{}
				termIDs = append(termIDs, row.TermID)
			}
			group.terms[row.TermID][row.CourseID] = row
		}
	}
	termNames := map[string]SummaryReference{}
	if charts && len(termIDs) > 0 {
		slices.Sort(termIDs)
		termIDs = slices.Compact(termIDs)
		if len(termIDs) > 100 {
			return nil, ErrUnavailable
		}
		missing := make([]string, 0, len(termIDs))
		for _, id := range termIDs {
			if preloadedTermRefs != nil {
				if ref, ok := preloadedTermRefs[id]; ok {
					termNames[id] = ref
					continue
				}
			}
			missing = append(missing, id)
		}
		if len(missing) > 0 {
			fetched, err := s.catalogSummaryTargets(ctx, catalog, "term", missing)
			if err != nil {
				return nil, err
			}
			for id, ref := range fetched {
				termNames[id] = ref
			}
		}
	}
	out := make([]ReviewSummary, 0, len(grouped))
	for id, group := range grouped {
		summary := summarizeCourses(maps.Values(group.courses), true, policy)
		summary.TargetID, summary.Kind = id, kind
		summary.Terms = []TermSummary{}
		for termID, courses := range group.terms {
			v := summarizeCourses(maps.Values(courses), false, policy)
			name := ""
			if term := termNames[termID]; term.Kind == "term" && term.SchoolID == school {
				name = term.Name
			}
			summary.Terms = append(summary.Terms, TermSummary{TermOrderKey: termNames[termID].TermOrderKey, TermID: termID, TermName: name, ReviewCount: v.ReviewCount, Dimensions: v.Dimensions, Recommendation: v.Recommendation})
		}
		slices.SortFunc(summary.Terms, func(a, b TermSummary) int {
			if a.TermOrderKey != b.TermOrderKey {
				return b.TermOrderKey - a.TermOrderKey
			}
			return strings.Compare(a.TermID, b.TermID)
		})
		out = append(out, summary)
	}
	slices.SortFunc(out, func(a, b ReviewSummary) int { return strings.Compare(a.TargetID, b.TargetID) })
	return out, nil
}
