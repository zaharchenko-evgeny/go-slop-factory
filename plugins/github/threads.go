package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

type threadReply struct {
	ThreadID string `json:"thread_id"`
	Body     string `json:"body"`
}

func summarizeReviews(f *vcs.PRFacts) {
	seenReviewer := map[string]bool{}
	seenHuman := map[string]bool{}
	latestByAuthor := map[string]string{}
	for _, rv := range f.Reviews {
		if !rv.IsBot && rv.Author != "" && rv.Author != f.Author {
			seenHuman[rv.Author] = true
		}
		if rv.Head != f.Head {
			continue
		}
		isFactory := reviewRe.MatchString(rv.Body)
		if rv.Author != "" && !isFactory {
			seenReviewer[rv.Author] = true
			if rv.Verdict == "approve" || rv.Verdict == "request_changes" {
				latestByAuthor[rv.Author] = rv.Verdict
			}
		}
		switch rv.Verdict {
		case "approve":
			f.ApprovedAtHead = true
			if !rv.IsBot {
				f.HumanApprovedAtHead = true
			}
		case "request_changes":
			f.ChangesRequestedAtHead = true
			if rv.IsBot && !isFactory {
				f.BotChangesRequestedAtHead = true
			} else if !rv.IsBot {
				f.HumanChangesRequestedAtHead = true
			}
		}
		if rv.IsBot && !isFactory {
			f.BotReviewedAtHead = true
		}
	}
	f.ApprovedAtHead = f.ApprovedAtHead && !f.ChangesRequestedAtHead
	f.HumanApprovedAtHead = f.HumanApprovedAtHead && !f.HumanChangesRequestedAtHead
	for author := range seenReviewer {
		f.ReviewersAtHead = append(f.ReviewersAtHead, author)
	}
	for author := range seenHuman {
		f.HumanReviewers = append(f.HumanReviewers, author)
	}
	for author, verdict := range latestByAuthor {
		switch verdict {
		case "approve":
			f.ApproversAtHead = append(f.ApproversAtHead, author)
		case "request_changes":
			f.ChangesRequestedByAtHead = append(f.ChangesRequestedByAtHead, author)
		}
	}
	sort.Strings(f.ReviewersAtHead)
	sort.Strings(f.HumanReviewers)
	sort.Strings(f.ApproversAtHead)
	sort.Strings(f.ChangesRequestedByAtHead)
}

// unresolvedThreadCount queries GitHub GraphQL for open, non-outdated review threads.
// If the endpoint does not serve /graphql (for example REST-only test mocks), it returns 0.
func (v *VCS) unresolvedThreadCount(ctx context.Context, repo string, number int) int {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return 0
	}
	const q = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){reviewThreads(first:100){nodes{isResolved isOutdated}}}}}`
	var resp struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					ReviewThreads struct {
						Nodes []struct {
							IsResolved bool `json:"isResolved"`
							IsOutdated bool `json:"isOutdated"`
						} `json:"nodes"`
					} `json:"reviewThreads"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	_, err := v.c.Do(ctx, http.MethodPost, "/graphql", map[string]any{
		"query":     q,
		"variables": map[string]any{"owner": owner, "name": name, "number": number},
	}, &resp)
	if err != nil {
		return 0
	}
	n := 0
	for _, node := range resp.Data.Repository.PullRequest.ReviewThreads.Nodes {
		if !node.IsResolved && !node.IsOutdated {
			n++
		}
	}
	return n
}

func parseThreadReplies(raw any) ([]threadReply, error) {
	if raw == nil {
		return nil, nil
	}
	if s, ok := raw.(string); ok {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, nil
		}
		var out []threadReply
		if err := json.Unmarshal([]byte(s), &out); err != nil {
			return nil, fmt.Errorf("pr.resolve_threads: decode replies JSON: %w", err)
		}
		return out, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("pr.resolve_threads: encode replies: %w", err)
	}
	var out []threadReply
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("pr.resolve_threads: decode replies: %w", err)
	}
	return out, nil
}

// resolveThreads replies to each listed review thread (when body is non-empty) and resolves it.
func (v *VCS) resolveThreads(ctx context.Context, eff core.Effect) error {
	replies, err := parseThreadReplies(eff.Args["replies"])
	if err != nil {
		return err
	}
	if len(replies) == 0 {
		return nil
	}
	const replyMut = `mutation($id:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$id,body:$body}){comment{id}}}`
	const resolveMut = `mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}`
	for _, r := range replies {
		id := strings.TrimSpace(r.ThreadID)
		if id == "" {
			return errors.New("pr.resolve_threads: empty thread_id")
		}
		if body := strings.TrimSpace(r.Body); body != "" {
			if _, err := v.c.Do(ctx, http.MethodPost, "/graphql", map[string]any{
				"query":     replyMut,
				"variables": map[string]any{"id": id, "body": body},
			}, nil); err != nil {
				return fmt.Errorf("reply to review thread %s: %w", id, err)
			}
		}
		if _, err := v.c.Do(ctx, http.MethodPost, "/graphql", map[string]any{
			"query":     resolveMut,
			"variables": map[string]any{"id": id},
		}, nil); err != nil {
			return fmt.Errorf("resolve review thread %s: %w", id, err)
		}
	}
	v.c.cache.invalidateSnapshots()
	return nil
}
