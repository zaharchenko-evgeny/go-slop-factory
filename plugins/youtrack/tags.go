package youtrack

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// ensureTags resolves tag ids by name via YouTrack's tag search (cached in-process), creating missing ones.
func (t *Tracker) ensureTags(ctx context.Context, names ...string) (map[string]string, error) {
	ids := make(map[string]string, len(names))
	for _, n := range names {
		id, err := t.ensureTag(ctx, n)
		if err != nil {
			return nil, err
		}
		ids[n] = id
	}
	return ids, nil
}

func (t *Tracker) ensureTag(ctx context.Context, name string) (string, error) {
	t.tagMu.Lock()
	id := t.tagIDs[name]
	t.tagMu.Unlock()
	if id != "" {
		return id, nil
	}
	var found []ytTag
	if _, err := t.c.Do(ctx, http.MethodGet, "/api/tags?fields=id,name&query="+url.QueryEscape(name)+fmt.Sprintf("&$top=%d", pageSize), nil, &found); err != nil {
		return "", err
	}
	t.tagMu.Lock()
	for _, tg := range found {
		t.tagIDs[tg.Name] = tg.ID
	}
	id = t.tagIDs[name]
	t.tagMu.Unlock()
	if id != "" {
		return id, nil
	}
	var created ytTag
	if _, err := t.c.Do(ctx, http.MethodPost, "/api/tags?fields=id,name", map[string]string{"name": name}, &created); err != nil {
		return "", err
	}
	t.tagMu.Lock()
	t.tagIDs[name] = created.ID
	t.tagMu.Unlock()
	return created.ID, nil
}
