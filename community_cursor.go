package reviews

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
)

const maximumCommunityPages = 100

type communityContinuation struct {
	After string `json:"after"`
	Pages int    `json:"pages"`
}

type cursorCipher struct {
	aead cipher.AEAD
	key  []byte
}

func (c cursorCipher) close() {
	clear(c.key)
}

func (s *Service) communityCursorCipher(ctx context.Context) (cursorCipher, error) {
	key, err := s.Repo.CommunityCursorKey(ctx)
	if err != nil {
		return cursorCipher{}, err
	}
	if len(key) != 32 {
		clear(key)
		return cursorCipher{}, ErrUnavailable
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		clear(key)
		return cursorCipher{}, ErrUnavailable
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		clear(key)
		return cursorCipher{}, ErrUnavailable
	}
	return cursorCipher{aead: aead, key: key}, nil
}

func openCommunityCursor(c cursorCipher, scope, token string) (communityContinuation, error) {
	var cursor communityContinuation
	if token == "" {
		return cursor, nil
	}
	if len(token) > 1024 {
		return cursor, ErrInput
	}
	sealed, err := base64.RawURLEncoding.Strict().DecodeString(token)
	size := c.aead.NonceSize()
	if err != nil || len(sealed) < size+c.aead.Overhead() {
		return cursor, ErrInput
	}
	raw, err := c.aead.Open(nil, sealed[:size], sealed[size:], []byte(scope))
	if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.After == "" || len(cursor.After) > 512 ||
		cursor.Pages < 1 || cursor.Pages >= maximumCommunityPages {
		return communityContinuation{}, ErrInput
	}
	return cursor, nil
}

func sealCommunityCursor(c cursorCipher, scope, after string, pages int) (string, error) {
	if after == "" || pages >= maximumCommunityPages {
		return "", nil
	}
	raw, err := json.Marshal(communityContinuation{After: after, Pages: pages})
	if err != nil {
		return "", ErrUnavailable
	}
	mac := hmac.New(sha256.New, c.key)
	_, _ = mac.Write([]byte("stuhelper:reviews-cursor-nonce\x00"))
	_, _ = mac.Write([]byte(scope))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(raw)
	nonce := mac.Sum(nil)[:c.aead.NonceSize()]
	return base64.RawURLEncoding.EncodeToString(c.aead.Seal(nonce, nonce, raw, []byte(scope))), nil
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
	defer aead.close()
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
