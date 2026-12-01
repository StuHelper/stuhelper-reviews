package postgres

func (t *transaction) EntryKeyByPublicID(id string) (string, error) {
	var key string
	err := t.tx.QueryRowContext(t.ctx, `SELECT entry_id FROM reviews.entry_public_ids WHERE public_id=$1`, id).Scan(&key)
	return key, safe(err)
}

func (t *transaction) EntryPublicIDs(keys []string) (map[string]string, error) {
	return t.entryIDMappings(`SELECT entry_id,public_id FROM reviews.entry_public_ids WHERE entry_id=ANY($1::text[])`, keys)
}

func (t *transaction) EntryKeysByPublicIDs(ids []string) (map[string]string, error) {
	return t.entryIDMappings(`SELECT public_id,entry_id FROM reviews.entry_public_ids WHERE public_id=ANY($1::text[])`, ids)
}

func (t *transaction) entryIDMappings(query string, values []string) (map[string]string, error) {
	rows, err := t.tx.QueryContext(t.ctx, query, values)
	if err != nil {
		return nil, safe(err)
	}
	defer rows.Close()
	ids := make(map[string]string, len(values))
	for rows.Next() {
		var key, id string
		if err := rows.Scan(&key, &id); err != nil {
			return nil, safe(err)
		}
		ids[key] = id
	}
	return ids, safe(rows.Err())
}
