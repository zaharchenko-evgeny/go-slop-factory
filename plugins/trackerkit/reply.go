package trackerkit

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// HumanCommenter is implemented by trackers that accept a human comment through the CLI
// (offline trackers such as sqlite and markdown).
type HumanCommenter interface {
	AddHumanComment(ctx context.Context, ref core.TaskRef, author, body string) (Comment, error)
}

// AddHumanComment appends a non-bot comment to the task so waiting stages and `factory ask --wait` see a human reply.
func (b *Base) AddHumanComment(ctx context.Context, ref core.TaskRef, author, body string) (Comment, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return Comment{}, errors.New("comment body is required")
	}
	if strings.TrimSpace(author) == "" {
		author = "human"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.get(ctx, ref.ID)
	if err != nil {
		return Comment{}, err
	}
	now := b.Now()
	c := Comment{
		ID:        fmt.Sprintf("c%d", len(t.Comments)+1),
		Author:    strings.TrimSpace(author),
		IsBot:     false,
		Body:      body,
		CreatedAt: now,
	}
	t.Comments = append(t.Comments, c)
	t.UpdatedAt = now
	if err := b.store.Save(ctx, t); err != nil {
		return Comment{}, fmt.Errorf("save human comment on %s:%s: %w", b.name, ref.ID, err)
	}
	return c, nil
}
