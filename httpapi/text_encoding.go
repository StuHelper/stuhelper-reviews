package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"slices"

	reviews "github.com/StuHelper/stuhelper-reviews"
)

type reviewCacheScopeKey struct{}

func withReviewCacheScope(r *http.Request, subject, school string) *http.Request {
	if subject == "" || school == "" {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), reviewCacheScopeKey{}, subject+":"+school))
}

func reviewCacheScope(r *http.Request) string {
	v, _ := r.Context().Value(reviewCacheScopeKey{}).(string)
	return v
}

const (
	reviewTextEncodingHeader = "X-Review-Text-Encoding"
	reviewTextEncodingV1     = "v1"
	reviewTextEncodingMedia  = "application/vnd.stuhelper.review-text.v1+json"
)

type reviewTextEncoding struct {
	TextEncoding string `json:"text_encoding"`
	Nonce        string `json:"nonce"`
	seed         reviewTextStream
	scratch      []byte
}

type reviewTextStream struct {
	x, y, z, w uint32
}

func newReviewTextEncoding() reviewTextEncoding {
	var nonce [16]byte
	rand.Read(nonce[:])
	return reviewTextEncoding{
		TextEncoding: reviewTextEncodingV1,
		Nonce:        base64.RawURLEncoding.EncodeToString(nonce[:]),
		seed: reviewTextStream{
			x: binary.LittleEndian.Uint32(nonce[:4]),
			y: binary.LittleEndian.Uint32(nonce[4:8]),
			z: binary.LittleEndian.Uint32(nonce[8:12]),
			w: binary.LittleEndian.Uint32(nonce[12:]),
		},
	}
}

func respondReviewText(w http.ResponseWriter, r *http.Request, plaintext any, err error, encode func(*reviewTextEncoding) any) {
	values := r.Header.Values(reviewTextEncodingHeader)
	if err != nil {
		w.Header().Add("Vary", reviewTextEncodingHeader)
		respond(w, plaintext, err)
		return
	}
	if len(values) != 1 || values[0] != reviewTextEncodingV1 {
		if scope := reviewCacheScope(r); scope != "" {
			respondConditional(w, r, "reviews/text:"+scope+":"+r.URL.Path+":"+r.URL.RawQuery, plaintext, plaintext, nil)
			return
		}
		w.Header().Add("Vary", reviewTextEncodingHeader)
		respond(w, plaintext, nil)
		return
	}
	w.Header().Add("Vary", reviewTextEncodingHeader)
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", reviewTextEncodingMedia)
		w.WriteHeader(http.StatusOK)
		return
	}
	encoding := newReviewTextEncoding()
	writeJSON(w, reviewTextEncodingMedia, encode(&encoding))
}

func respondReviewPage(w http.ResponseWriter, r *http.Request, page reviews.Page, err error) {
	respondReviewText(w, r, page, err, func(encoding *reviewTextEncoding) any {
		page.Items = encoding.views(page.Items)
		return struct {
			reviews.Page
			reviewTextEncoding
		}{page, *encoding}
	})
}

func respondReviewView(w http.ResponseWriter, r *http.Request, view reviews.View, err error) {
	respondReviewText(w, r, view, err, func(encoding *reviewTextEncoding) any {
		return struct {
			reviews.View
			reviewTextEncoding
		}{encoding.view(view), *encoding}
	})
}

func (e *reviewTextEncoding) views(views []reviews.View) []reviews.View {
	out := slices.Clone(views)
	for i := range out {
		out[i] = e.view(out[i])
	}
	return out
}

// Encode copies of the HTTP view so shared text stays plaintext.
func (e *reviewTextEncoding) view(v reviews.View) reviews.View {
	v.Title = e.text(v.Title, v.ID+":title")
	v.Body = e.text(v.Body, v.ID+":body")
	v.Appends = slices.Clone(v.Appends)
	for i := range v.Appends {
		item := &v.Appends[i]
		item.Body = e.text(item.Body, item.ID+":append")
	}
	if v.ReplyPreview != nil {
		preview := e.views(*v.ReplyPreview)
		v.ReplyPreview = &preview
	}
	return v
}

// V1 uses a public nonce and a selector-specific byte stream to obscure text.
func (e *reviewTextEncoding) text(value, selector string) string {
	if value == "" {
		return ""
	}
	var hash uint32 = 2166136261
	for i := 0; i < len(selector); i++ {
		hash = (hash ^ uint32(selector[i])) * 16777619
	}
	stream := e.seed
	stream.w ^= hash
	if stream == (reviewTextStream{}) {
		stream.x = 1
	}
	size := len(value) + base64.RawURLEncoding.EncodedLen(len(value))
	e.scratch = slices.Grow(e.scratch[:0], size)[:size]
	data, encoded := e.scratch[:len(value)], e.scratch[len(value):]
	copy(data, value)
	tail := data
	for len(tail) >= 4 {
		word := binary.LittleEndian.Uint32(tail)
		binary.LittleEndian.PutUint32(tail, word^stream.next())
		tail = tail[4:]
	}
	if len(tail) > 0 {
		word := stream.next()
		for i := range tail {
			tail[i] ^= byte(word >> (8 * i))
		}
	}
	base64.RawURLEncoding.Encode(encoded, data)
	return string(encoded)
}

func (s *reviewTextStream) next() uint32 {
	t := s.x ^ (s.x << 11)
	s.x, s.y, s.z = s.y, s.z, s.w
	s.w ^= (s.w >> 19) ^ t ^ (t >> 8)
	return s.w
}
