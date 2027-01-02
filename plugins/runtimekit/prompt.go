package runtimekit

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

var includeDirective = regexp.MustCompile(`\{\{\s*include\s+"([^"]+)"\s*\}\}`)

// RoleOperator is the role of the agent that talks with the person for the factory: how it words their
// tasks and answers. No node runs it, `factory describe` and the operator's MCP server pass it on.
const RoleOperator = "operator"

// LoadRolePrompt returns a role's Markdown identity: its prompt file (default roles/<name>/role.md) with
// every {{ include "path" }} replaced by that file, recursively. Nothing else in the file is interpreted.
func LoadRolePrompt(def core.Definition, roleName string) (string, error) {
	role, ok := Config(def).Roles[roleName]
	if !ok {
		return "", fmt.Errorf("unknown role %q", roleName)
	}
	rel := role.Prompt
	if rel == "" {
		rel = filepath.Join("roles", roleName, "role.md")
	}
	return loadPromptFile(def, rel, nil)
}

func loadPromptFile(def core.Definition, rel string, stack []string) (string, error) {
	p, err := core.SafeJoin(def.Dir, rel)
	if err != nil {
		return "", err
	}
	p = filepath.Clean(p)
	for _, s := range stack {
		if s == p {
			return "", fmt.Errorf("include cycle: %s -> %s", strings.Join(stack, " -> "), p)
		}
	}
	src, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	stack = append(append([]string(nil), stack...), p)
	var firstErr error
	out := includeDirective.ReplaceAllStringFunc(string(src), func(m string) string {
		if firstErr != nil {
			return m
		}
		text, err := loadPromptFile(def, includeDirective.FindStringSubmatch(m)[1], stack)
		if err != nil {
			firstErr = fmt.Errorf("include in %s: %w", rel, err)
		}
		return text
	})
	return out, firstErr
}

func lineCount(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	if len(b) == 0 {
		return 0, nil
	}
	n := bytes.Count(b, []byte("\n"))
	if b[len(b)-1] != '\n' {
		n++
	}
	return n, nil
}

// CheckPromptBudgets validates role/agents_md/lessons line counts against workflow limits.
func CheckPromptBudgets(def core.Definition) []error {
	limits := def.Workflow.Settings.Limits.PromptLines
	var errs []error
	check := func(kind, path string) {
		max, ok := limits[kind]
		if !ok || max <= 0 {
			return
		}
		n, err := lineCount(path)
		if err != nil {
			if !os.IsNotExist(err) {
				errs = append(errs, err)
			}
			return
		}
		if n > max {
			rel, _ := filepath.Rel(def.Dir, path)
			errs = append(errs, fmt.Errorf("%s: %d lines exceeds %s budget of %d", rel, n, kind, max))
		}
	}
	roleFiles, _ := filepath.Glob(filepath.Join(def.Dir, "roles", "*", "role.md"))
	sort.Strings(roleFiles)
	for _, f := range roleFiles {
		check("role", f)
	}
	check("agents_md", filepath.Join(def.Dir, "AGENTS.md"))
	lessons, _ := filepath.Glob(filepath.Join(def.Dir, "lessons", "*.md"))
	sort.Strings(lessons)
	for _, f := range lessons {
		check("lessons", f)
	}
	return errs
}
