// Package trackerkit holds helpers shared by the tracker adapters: effect
// argument parsing, scoped-label replacement and comment heuristics.
package trackerkit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

const (
	LessonLabel  = "factory:lesson"
	BlockedLabel = "factory:blocked"
)

// Str renders an effect arg as a string ("" for nil).
func Str(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

// ArgValue returns args["value"] as a string.
func ArgValue(eff core.Effect) string { return Str(eff.Args["value"]) }

// StrList converts a scalar, []string or []any arg to a string slice.
func StrList(v any) []string {
	switch t := v.(type) {
	case nil:
		return nil
	case []string:
		return append([]string(nil), t...)
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s := Str(x); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		if s := Str(v); s != "" {
			return []string{s}
		}
	}
	return nil
}

// ScopedReplace adds label to labels, dropping other labels that share the
// same scoped prefix (e.g. "risk:"). Order of the remaining labels is kept.
func ScopedReplace(labels []string, label string, prefixes []string) []string {
	var drop string
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(label, p) {
			drop = p
			break
		}
	}
	out := make([]string, 0, len(labels)+1)
	found := false
	for _, l := range labels {
		if l == label {
			if !found {
				out = append(out, l)
			}
			found = true
			continue
		}
		if drop != "" && strings.HasPrefix(l, drop) {
			continue
		}
		out = append(out, l)
	}
	if !found {
		out = append(out, label)
	}
	return out
}

// Without removes label from labels.
func Without(labels []string, label string) []string {
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		if l != label {
			out = append(out, l)
		}
	}
	return out
}

// Has reports whether labels contains l.
func Has(labels []string, l string) bool {
	for _, x := range labels {
		if x == l {
			return true
		}
	}
	return false
}

// FieldSet is a parsed field.set effect.
type FieldSet struct{ Name, Value string }

// ResolveField parses field.set args. Either {name, value} or the size-bucket
// form {name, from|value: <number>, sizes: {XS: 50, S: 150, ...}}, which picks
// the smallest bucket whose limit is >= the number (the largest bucket when
// the number exceeds all limits). A non-numeric from/value is looked up as a
// bucket name and passed through when unknown.
func ResolveField(args map[string]any) (FieldSet, error) {
	name := Str(args["name"])
	if name == "" {
		return FieldSet{}, fmt.Errorf("field.set requires args.name")
	}
	raw := Str(args["from"])
	if raw == "" {
		raw = Str(args["value"])
	}
	sizes, _ := args["sizes"].(map[string]any)
	if len(sizes) == 0 {
		return FieldSet{Name: name, Value: raw}, nil
	}
	n, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return FieldSet{Name: name, Value: raw}, nil
	}
	type bucket struct {
		name  string
		limit float64
	}
	buckets := make([]bucket, 0, len(sizes))
	for k, v := range sizes {
		lim, err := strconv.ParseFloat(Str(v), 64)
		if err != nil {
			return FieldSet{}, fmt.Errorf("field.set size %q: limit %v is not a number", k, v)
		}
		buckets = append(buckets, bucket{k, lim})
	}
	sort.Slice(buckets, func(i, j int) bool {
		if buckets[i].limit != buckets[j].limit {
			return buckets[i].limit < buckets[j].limit
		}
		return buckets[i].name < buckets[j].name
	})
	for _, b := range buckets {
		if n <= b.limit {
			return FieldSet{Name: name, Value: b.name}, nil
		}
	}
	return FieldSet{Name: name, Value: buckets[len(buckets)-1].name}, nil
}

// TaskKeyMarker is the hidden mark by which a remote tracker finds the task it made for key.
func TaskKeyMarker(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "<!-- factory:task:" + hex.EncodeToString(sum[:16]) + " -->"
}

// LastHumanAfterBot reports whether the factory has already commented and a
// human with access to the project has commented since its last comment.
func LastHumanAfterBot(comments []Comment) bool {
	lastBot := -1
	for i, c := range comments {
		if c.IsBot && !c.Outsider {
			lastBot = i
		}
	}
	if lastBot < 0 {
		return false
	}
	for _, c := range comments[lastBot+1:] {
		if !c.IsBot && !c.Outsider {
			return true
		}
	}
	return false
}

// ChildSpecs extracts child issue specs from issue.create args: either
// args.children (list of maps) or a single issue in args itself.
func ChildSpecs(args map[string]any) []ChildIssueSpec {
	one := func(m map[string]any) (ChildIssueSpec, bool) {
		title := Str(m["title"])
		if title == "" {
			return ChildIssueSpec{}, false
		}
		spec := ChildIssueSpec{
			Title:  title,
			Body:   Str(m["body"]),
			Repo:   Str(m["repo"]),
			Labels: StrList(m["labels"]),
		}
		if f, ok := m["fields"].(map[string]any); ok {
			spec.Fields = map[string]string{}
			for k, v := range f {
				spec.Fields[k] = Str(v)
			}
		} else if f, ok := m["fields"].(map[string]string); ok {
			spec.Fields = core.CloneMap(f)
		}
		return spec, true
	}
	var out []ChildIssueSpec
	switch t := args["children"].(type) {
	case []ChildIssueSpec:
		return t
	case []any:
		for _, x := range t {
			switch m := x.(type) {
			case map[string]any:
				if s, ok := one(m); ok {
					out = append(out, s)
				}
			case ChildIssueSpec:
				out = append(out, m)
			}
		}
	}
	if len(out) == 0 {
		if s, ok := one(args); ok {
			out = append(out, s)
		}
	}
	return out
}

// LessonFromArgs extracts a lesson from lesson.record args (flat or under "lesson").
func LessonFromArgs(args map[string]any) (Lesson, error) {
	m := args
	if l, ok := args["lesson"].(map[string]any); ok {
		m = l
	}
	text := Str(m["text"])
	if text == "" {
		text = Str(m["value"])
	}
	if text == "" {
		return Lesson{}, fmt.Errorf("lesson.record requires text")
	}
	return Lesson{Scope: Str(m["scope"]), Target: Str(m["target"]), Text: text, Evidence: Str(m["evidence"])}, nil
}

// FormatLesson renders a lesson as a comment body.
func FormatLesson(l Lesson) string {
	var b strings.Builder
	b.WriteString("Lesson")
	if l.Scope != "" || l.Target != "" {
		fmt.Fprintf(&b, " [%s %s]", l.Scope, l.Target)
	}
	b.WriteString(": " + l.Text)
	if l.Evidence != "" {
		b.WriteString("\n\nEvidence: " + l.Evidence)
	}
	return b.String()
}

// ScopeMatches reports whether every scope key/value is present in fields.
func ScopeMatches(scope, fields map[string]string) bool {
	for k, v := range scope {
		if fields[k] != v {
			return false
		}
	}
	return true
}

// RefText writes the reference to a task as text on tracker home: a number as #7, which trackers show
// as a link, and a task of another tracker with its tracker.
func RefText(ref core.TaskRef, home string) string {
	switch {
	case ref.Tracker != home:
		return ref.String()
	case strings.Trim(ref.ID, "0123456789") == "":
		return "#" + ref.ID
	}
	return ref.ID
}

// ParseRef reads what RefText wrote.
func ParseRef(text, home string) core.TaskRef {
	if tracker, id, ok := strings.Cut(text, ":"); ok {
		return core.TaskRef{Tracker: tracker, ID: id}
	}
	return core.TaskRef{Tracker: home, ID: strings.TrimPrefix(text, "#")}
}
