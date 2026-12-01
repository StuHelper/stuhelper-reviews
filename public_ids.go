package reviews

import "context"

// ValidPublicID reports whether a review or reply ID is a case-sensitive
// public identifier. Internal entry keys are never accepted as public IDs.
func ValidPublicID(id string) bool {
	if len(id) != 12 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return false
		}
	}
	return true
}

// ResolvePublicID translates an API identifier to an internal entry key. Callers
// must still apply the entry's current visibility and permission checks.
func (s *Service) ResolvePublicID(ctx context.Context, id string) (string, error) {
	if !ValidPublicID(id) {
		return "", ErrNotFound
	}
	var key string
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		var err error
		key, err = t.EntryKeyByPublicID(id)
		return err
	})
	return key, err
}

// PublicIDs translates trusted internal entry keys at an API boundary. Keys
// without an assigned ID are absent from the returned map.
func (s *Service) PublicIDs(ctx context.Context, keys []string) (map[string]string, error) {
	if len(keys) == 0 {
		return map[string]string{}, nil
	}
	var ids map[string]string
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		var err error
		ids, err = t.EntryPublicIDs(keys)
		return err
	})
	return ids, err
}
