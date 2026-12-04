package reviews

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
)

const maximumCommunityPages = 100

type communityContinuation struct {
	After string `json:"after"`
	Pages int    `json:"pages"`
}

func (s *Service) communityCursorCipher(ctx context.Context) (cipher.AEAD, error) {
	key, err := s.Repo.CommunityCursorKey(ctx)
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, ErrUnavailable
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrUnavailable
	}
	return cipher.NewGCM(block)
}

func openCommunityCursor(aead cipher.AEAD, scope, token string) (communityContinuation, error) {
	var cursor communityContinuation
	if token == "" {
		return cursor, nil
	}
	if len(token) > 1024 {
		return cursor, ErrInput
	}
	sealed, err := base64.RawURLEncoding.Strict().DecodeString(token)
	size := aead.NonceSize()
	if err != nil || len(sealed) < size+aead.Overhead() {
		return cursor, ErrInput
	}
	raw, err := aead.Open(nil, sealed[:size], sealed[size:], []byte(scope))
	if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.After == "" || len(cursor.After) > 512 ||
		cursor.Pages < 1 || cursor.Pages >= maximumCommunityPages {
		return communityContinuation{}, ErrInput
	}
	return cursor, nil
}

func sealCommunityCursor(aead cipher.AEAD, scope, after string, pages int) (string, error) {
	if after == "" || pages >= maximumCommunityPages {
		return "", nil
	}
	raw, err := json.Marshal(communityContinuation{After: after, Pages: pages})
	if err != nil {
		return "", ErrUnavailable
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", ErrUnavailable
	}
	return base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, raw, []byte(scope))), nil
}

// CommunityPage applies the served page boundary to Reviews and delegated
// Open Platform reads. owner is the verified requesting account whose cursor
// must remain private, including when the reviews principal is an observer.
func (s *Service) CommunityPage(ctx context.Context, p Principal, owner string, f Filter) (Page, error) {
	if owner == "" || f.Owner != "" || f.Limit < 1 || f.Limit > 100 {
		return Page{}, ErrInput
	}
	school, err := s.contentScope(ctx, p, f.SchoolID)
	if err != nil {
		return Page{}, err
	}
	ctx = context.WithValue(ctx, readingAdmissionKey{}, readingAdmission{s, p, school})
	f.SchoolID = school
	if f.Sort == "" {
		f.Sort = "id"
	}
	scope := hash([]string{"reviews", owner, cursorScope(f)})
	aead, err := s.communityCursorCipher(ctx)
	if err != nil {
		return Page{}, err
	}
	cursor, err := openCommunityCursor(aead, scope, f.After)
	if err != nil {
		return Page{}, err
	}
	f.After = cursor.After
	out, err := s.List(ctx, p, f)
	if err != nil {
		return Page{}, err
	}
	out.Next, err = sealCommunityCursor(aead, scope, out.Next, cursor.Pages+1)
	return out, err
}
