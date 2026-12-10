package reviews

import (
	"context"
	"maps"
	"slices"
	"time"
)

type DisclosureQuery struct{ Subject, School, Course, Term string }
type disclosureReadResult struct {
	Facts DisclosureFacts
	Err   error
}
type disclosureReadCache struct {
	provider DisclosureProvider
	results  map[DisclosureQuery]disclosureReadResult
}

func (c *disclosureReadCache) Facts(ctx context.Context, p Principal, school, course, term string) (DisclosureFacts, error) {
	key := DisclosureQuery{p.Subject, school, course, term}
	if v, ok := c.results[key]; ok {
		return v.Facts, v.Err
	}
	facts, err := c.provider.Facts(ctx, p, school, course, term)
	c.results[key] = disclosureReadResult{facts, err}
	return facts, err
}

// Current disclosure results live only for one read. Count and preview use the
// same authorized facts, including when the same author replied many times.
func (s *Service) withReadCache() *Service {
	copy := *s
	if s.Disclosures != nil {
		copy.Disclosures = &disclosureReadCache{s.Disclosures, map[DisclosureQuery]disclosureReadResult{}}
	}
	return &copy
}

type BatchDisclosureProvider interface {
	FactsBatch(context.Context, []DisclosureQuery) (map[DisclosureQuery]DisclosureFacts, error)
}
type BatchProfiles interface {
	LookupBatch(context.Context, []string) (map[string]Profile, error)
}

func disclosureQuery(entry Entry) DisclosureQuery {
	course, term := entry.DisclosureCourse, entry.DisclosureTerm
	if entry.Input.Kind == "course" {
		course, term = entry.Input.TargetID, entry.Input.TermID
	}
	return DisclosureQuery{entry.Owner, entry.SchoolID, course, term}
}
func (s *Service) prefetchDisclosureFacts(ctx context.Context, entries []Entry) {
	cache, ok := s.Disclosures.(*disclosureReadCache)
	if !ok {
		return
	}
	provider, ok := cache.provider.(BatchDisclosureProvider)
	if !ok {
		return
	}
	keys := []DisclosureQuery{}
	seen := map[DisclosureQuery]bool{}
	for _, entry := range entries {
		if len(entry.Input.Disclosures) == 0 && !entry.TeacherReply {
			continue
		}
		key := disclosureQuery(entry)
		if _, ok := cache.results[key]; ok || seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	for batch := range slices.Chunk(keys, 100) {
		work, cancel := s.externalCtx(ctx)
		start := time.Now()
		rows, err := provider.FactsBatch(work, batch)
		cancel()
		s.emitDiagnostic(ctx, "disclosure_facts", "disclosures", start, err)
		for _, key := range batch {
			fact, ok := rows[key]
			resultErr := err
			if resultErr == nil && !ok {
				resultErr = ErrUnavailable
			}
			cache.results[key] = disclosureReadResult{fact, resultErr}
		}
	}
}

func (s *Service) attachAuthorProfiles(ctx context.Context, items []View, indices map[string][]int, own bool) error {
	owners := slices.Sorted(maps.Keys(indices))
	batch, batched := s.Profiles.(BatchProfiles)
	for chunk := range slices.Chunk(owners, 100) {
		profiles := map[string]Profile{}
		if batched {
			work, cancel := s.externalCtx(ctx)
			start := time.Now()
			rows, err := batch.LookupBatch(work, chunk)
			cancel()
			s.emitDiagnostic(ctx, "profile_lookup", "profiles", start, err)
			if err != nil && !own {
				return wrapExternalErr(ctx, err)
			}
			if err == nil {
				profiles = rows
			}
		} else {
			for _, owner := range chunk {
				row, err := s.lookupProfile(ctx, owner)
				if err != nil {
					if !own {
						return err
					}
					continue
				}
				profiles[owner] = row
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, owner := range chunk {
			row, ok := profiles[owner]
			if !ok {
				if !own {
					return ErrUnavailable
				}
				continue
			}
			for _, idx := range indices[owner] {
				items[idx].Author.Profile = &row
			}
		}
	}
	return nil
}
