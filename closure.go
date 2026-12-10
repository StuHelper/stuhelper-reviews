package reviews

import "context"

// AnonymizeOwner is a trusted module port. The closure marker also fences
// publications already in flight when the account closes.
func (s *Service) AnonymizeOwner(ctx context.Context, owner, id string) error {
	if owner == "" || len(owner) > 2048 || len(id) != 36 {
		return ErrInput
	}
	err := s.Repo.Transaction(ctx, func(t Transaction) error { return t.CloseOwner(owner, id, s.now()) })
	if err == nil {
		s.invalidateSummaryCache()
	}
	return err
}
