package groupkit

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// choiceMark ends a comment whose text is free: the reader sees a normal message, the factory the choice.
// It stands on a line of its own, so the mark in a quoted comment does not count.
var choiceMark = regexp.MustCompile(`(?:^|\n)\s*<!-- answer: ([^\n]+?) -->\s*$`)

// WithChoice returns text as a comment that answers a step with reply, one of the texts in Question.Answers.
func WithChoice(cw *core.CompiledWorkflow, text, reply string) (string, error) {
	steps, err := stepsOf(cw)
	if err != nil {
		return "", err
	}
	var known []string
	for node, s := range steps {
		for _, o := range s.answers {
			known = append(known, s.reply(node, o.Name))
		}
	}
	slices.Sort(known)
	known = slices.Compact(known)
	if !slices.Contains(known, reply) {
		return "", fmt.Errorf("no step takes the answer %q (possible: %s)", reply, strings.Join(known, ", "))
	}
	return WithoutChoice(text) + "\n\n<!-- answer: " + reply + " -->", nil
}

// WithoutChoice returns the text of a comment as a person reads it.
func WithoutChoice(body string) string {
	return strings.TrimSpace(choiceMark.ReplaceAllString(body, ""))
}

// chosen splits a comment into the answer that it gives and the reason. Without a mark the answer has to
// stand alone on the first line: in "merge conflicts are left" nobody agreed to a merge.
func chosen(body string) (choice, reason string) {
	if m := choiceMark.FindStringSubmatch(body); m != nil {
		return m[1], WithoutChoice(body)
	}
	first, rest, _ := strings.Cut(strings.TrimSpace(body), "\n")
	first = strings.Trim(strings.TrimSpace(first), "/`*.!:")
	return strings.Join(strings.Fields(first), " "), strings.TrimSpace(rest)
}
