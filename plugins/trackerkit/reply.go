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

// PersonCommenter is implemented by a hosted tracker, which knows by the account who wrote a comment. So
// an answer has to come from the account of the person, and runs where their token is. The factory hears
// it like any other comment there.
type PersonCommenter interface {
	CommentAsPerson(ctx context.Context, ref core.TaskRef, body string) (Comment, error)
}

// CheckPersonComment refuses a text that the factory would not take for the words of a person.
func CheckPersonComment(body string) error {
	if strings.TrimSpace(body) == "" {
		return errors.New("comment body is required")
	}
	if strings.Contains(body, "<!-- factory:") {
		return errors.New("the text holds a marker of the factory, so it would not count as an answer")
	}
	return nil
}

// CanReply reports whether a person can answer on tr through the factory.
func CanReply(tr core.Tracker) bool {
	_, local := tr.(HumanCommenter)
	_, hosted := tr.(PersonCommenter)
	return local || hosted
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
	unlock, err := b.lock(ctx) // the daemon writes the same task from another process
	if err != nil {
		return Comment{}, err
	}
	defer unlock()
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
