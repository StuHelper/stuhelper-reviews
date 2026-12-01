package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"

	reviews "github.com/StuHelper/stuhelper-reviews"
)

func (h Handler) resolveOptionalEntryID(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	return h.Service.ResolvePublicID(ctx, id)
}

func publicID(ids map[string]string, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	if visibleID, ok := ids[id]; ok && visibleID != "" {
		return visibleID, nil
	}
	return "", reviews.ErrUnavailable
}

// Chronological and ranked cursors carry extra sort keys. Keep those keys and
// replace only the entry ID, preserving the internal ordering and filter scope.
func mapEntryCursor(after, sort string, mapID func(string) (string, error)) (string, error) {
	if after == "" {
		return "", nil
	}
	if sort == "" || sort == "id" {
		return mapID(after)
	}
	if len(after) > 512 {
		return "", reviews.ErrInput
	}
	raw, err := base64.RawURLEncoding.DecodeString(after)
	if err != nil {
		return "", reviews.ErrInput
	}
	var cursor map[string]json.RawMessage
	var id string
	if json.Unmarshal(raw, &cursor) != nil || json.Unmarshal(cursor["id"], &id) != nil || id == "" {
		return "", reviews.ErrInput
	}
	mapped, err := mapID(id)
	if err != nil {
		return "", err
	}
	cursor["id"], _ = json.Marshal(mapped)
	raw, err = json.Marshal(cursor)
	if err != nil {
		return "", reviews.ErrInput
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func entryCursorID(after, sort string) (string, error) {
	var id string
	_, err := mapEntryCursor(after, sort, func(value string) (string, error) {
		id = value
		return value, nil
	})
	return id, err
}

func (h Handler) internalEntryCursor(ctx context.Context, after, sort string) (string, error) {
	return mapEntryCursor(after, sort, func(id string) (string, error) {
		return h.Service.ResolvePublicID(ctx, id)
	})
}

func publicEntryCursor(after, sort string, ids map[string]string) (string, error) {
	return mapEntryCursor(after, sort, func(id string) (string, error) { return publicID(ids, id) })
}

func viewEntryIDs(ids []string, views []reviews.View) []string {
	for _, view := range views {
		ids = append(ids, view.ID, view.RootID, view.ParentID)
		if view.ReplyPreview != nil {
			ids = viewEntryIDs(ids, *view.ReplyPreview)
		}
	}
	return ids
}

func replaceViewIDs(views []reviews.View, ids map[string]string) ([]reviews.View, error) {
	out := slices.Clone(views)
	for i := range out {
		view := &out[i]
		for _, id := range []*string{&view.ID, &view.RootID, &view.ParentID} {
			var err error
			if *id, err = publicID(ids, *id); err != nil {
				return nil, err
			}
		}
		if view.ReplyPreview != nil {
			preview, err := replaceViewIDs(*view.ReplyPreview, ids)
			if err != nil {
				return nil, err
			}
			view.ReplyPreview = &preview
		}
	}
	return out, nil
}

func (h Handler) publicViews(ctx context.Context, views []reviews.View) ([]reviews.View, error) {
	ids, err := h.Service.PublicIDs(ctx, viewEntryIDs(nil, views))
	if err != nil {
		return nil, err
	}
	return replaceViewIDs(views, ids)
}

func (h Handler) respondEntryView(w http.ResponseWriter, r *http.Request, view reviews.View, err error) {
	if err == nil {
		var views []reviews.View
		if views, err = h.publicViews(r.Context(), []reviews.View{view}); err == nil {
			view = views[0]
		}
	}
	respondReviewView(w, r, view, err)
}

func (h Handler) respondEntryPage(w http.ResponseWriter, r *http.Request, page reviews.Page, sort string, err error) {
	if err == nil {
		page, err = h.publicEntryPage(r.Context(), page, sort)
	}
	respondReviewPage(w, r, page, err)
}

func (h Handler) publicEntryPage(ctx context.Context, page reviews.Page, sort string) (reviews.Page, error) {
	cursorID, err := entryCursorID(page.Next, sort)
	if err != nil {
		return reviews.Page{}, reviews.ErrUnavailable
	}
	ids, err := h.Service.PublicIDs(ctx, viewEntryIDs([]string{cursorID}, page.Items))
	if err != nil {
		return reviews.Page{}, err
	}
	page.Next, err = publicEntryCursor(page.Next, sort, ids)
	if err != nil {
		return reviews.Page{}, err
	}
	page.Items, err = replaceViewIDs(page.Items, ids)
	return page, err
}

func (h Handler) respondEntryResult(w http.ResponseWriter, r *http.Request, result reviews.Result, err error) {
	if err == nil {
		var ids map[string]string
		if ids, err = h.Service.PublicIDs(r.Context(), []string{result.ID}); err == nil {
			result.ID, err = publicID(ids, result.ID)
		}
	}
	respond(w, result, err)
}

func (h Handler) publicVotes(ctx context.Context, votes []reviews.OwnVote) error {
	internal := make([]string, 0, len(votes)*2)
	for _, vote := range votes {
		internal = append(internal, vote.ID, vote.RootID)
	}
	ids, err := h.Service.PublicIDs(ctx, internal)
	if err != nil {
		return err
	}
	for i := range votes {
		for _, id := range []*string{&votes[i].ID, &votes[i].RootID} {
			if *id, err = publicID(ids, *id); err != nil {
				return err
			}
		}
	}
	return nil
}
