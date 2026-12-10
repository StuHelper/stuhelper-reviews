package postgres

func (t *transaction) EntryKeyByPublicID(id string) (string, error) {
	key, err := t.q.GetEntryKeyByPublicID(t.ctx, id)
	return key, safe(err)
}

func (t *transaction) EntryPublicIDs(keys []string) (map[string]string, error) {
	rows, err := t.q.ListEntryPublicIDs(t.ctx, keys)
	if err != nil {
		return nil, safe(err)
	}
	ids := make(map[string]string, len(rows))
	for _, row := range rows {
		ids[row.EntryID] = row.PublicID
	}
	return ids, nil
}

func (t *transaction) EntryKeysByPublicIDs(ids []string) (map[string]string, error) {
	rows, err := t.q.ListEntryKeysByPublicIDs(t.ctx, ids)
	if err != nil {
		return nil, safe(err)
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		out[row.PublicID] = row.EntryID
	}
	return out, nil
}
