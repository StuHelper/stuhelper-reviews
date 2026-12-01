package httpapi

import (
	"context"
	"errors"

	reviews "github.com/StuHelper/stuhelper-reviews"
)

func (h Handler) publicAdminEntries(ctx context.Context, entries []reviews.AdminEntry, after, sort string) (string, error) {
	cursorID, err := entryCursorID(after, sort)
	if err != nil {
		return "", err
	}
	keys := make([]string, 0, 4*len(entries)+1)
	keys = append(keys, cursorID)
	for _, entry := range entries {
		keys = append(keys, entry.ID, entry.RootID, entry.ParentID, entry.Input.ParentID)
	}
	ids, err := h.Service.PublicIDs(ctx, keys)
	if err != nil {
		return "", err
	}
	for i := range entries {
		entry := &entries[i]
		if err := replaceEntryIDs(ids, &entry.ID, &entry.RootID, &entry.ParentID, &entry.Input.ParentID); err != nil {
			return "", err
		}
	}
	return publicEntryCursor(after, sort, ids)
}

func replaceEntryIDs(ids map[string]string, fields ...*string) error {
	for _, field := range fields {
		id, err := publicID(ids, *field)
		if err != nil {
			return err
		}
		*field = id
	}
	return nil
}

func (h Handler) resolveDraftInput(ctx context.Context, input *reviews.Input) error {
	parent, err := h.resolveOptionalEntryID(ctx, input.ParentID)
	if err != nil {
		return err
	}
	input.ParentID = parent
	return nil
}

// Draft lists share a keyset between ordinary drafts and withdrawn entries.
func (h Handler) draftPageAfter(ctx context.Context, after string) (string, error) {
	if after == "" {
		return "", nil
	}
	key, err := h.Service.ResolvePublicID(ctx, after)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, reviews.ErrNotFound) {
		return "", err
	}
	ids, err := h.Service.PublicIDs(ctx, []string{after})
	if err != nil {
		return "", err
	}
	if ids[after] != "" {
		return "", reviews.ErrInput
	}
	return after, nil
}

func (h Handler) publicDraftViews(ctx context.Context, drafts []reviews.DraftView) error {
	keys := make([]string, 0, 4*len(drafts))
	for _, draft := range drafts {
		keys = append(keys, draft.RootID, draft.ParentID, draft.Input.ParentID)
		if draft.Withdrawn {
			keys = append(keys, draft.ID)
		}
	}
	ids, err := h.Service.PublicIDs(ctx, keys)
	if err != nil {
		return err
	}
	for i := range drafts {
		draft := &drafts[i]
		if !draft.Withdrawn {
			// An old ordinary draft may have saved an unverified parent.
			// Keep the draft readable and expose only resolvable references.
			draft.RootID = ids[draft.RootID]
			draft.ParentID = ids[draft.ParentID]
			draft.Input.ParentID = ids[draft.Input.ParentID]
			continue
		}
		if err := replaceEntryIDs(ids, &draft.ID, &draft.RootID, &draft.ParentID, &draft.Input.ParentID); err != nil {
			return err
		}
	}
	return nil
}

func (h Handler) publicComposerIDs(ctx context.Context, composer *reviews.Composer) error {
	keys := make([]string, 0, len(composer.OwnEntryIDs)+1)
	keys = append(keys, composer.OwnEntryIDs...)
	keys = append(keys, composer.OwnDraftID)
	ids, err := h.Service.PublicIDs(ctx, keys)
	if err != nil {
		return err
	}
	if public := ids[composer.OwnDraftID]; public != "" {
		composer.OwnDraftID = public
	}
	for i := range composer.OwnEntryIDs {
		if err := replaceEntryIDs(ids, &composer.OwnEntryIDs[i]); err != nil {
			return err
		}
	}
	return nil
}
