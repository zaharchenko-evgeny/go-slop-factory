package runtimekit

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/template"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// safeJoin resolves rel under dir and rejects paths that escape it.
func safeJoin(dir, rel string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("path %q must be relative", rel)
	}
	p := filepath.Join(dir, rel)
	r, err := filepath.Rel(dir, p)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes %s", rel, dir)
	}
	return p, nil
}

// RenderRolePrompt renders a role's prompt template with data.
// Template functions: include (recursive, cycle-checked), join, default.
func RenderRolePrompt(def core.Definition, roleName string, data map[string]any) (string, error) {
	role, ok := def.Factory.Roles[roleName]
	if !ok {
		return "", fmt.Errorf("unknown role %q", roleName)
	}
	rel := role.Prompt
	if rel == "" {
		rel = filepath.Join("roles", roleName, "role.md")
	}
	return renderFile(def, rel, data, nil)
}

func renderFile(def core.Definition, rel string, data map[string]any, stack []string) (string, error) {
	p, err := safeJoin(def.Dir, rel)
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
	funcs := template.FuncMap{
		"include": func(name string) (string, error) { return renderFile(def, name, data, stack) },
		"join":    func(sep string, items []string) string { return strings.Join(items, sep) },
		"default": func(def, v any) any {
			if v == nil || v == "" || v == false {
				return def
			}
			return v
		},
	}
	t, err := template.New(filepath.Base(p)).Funcs(funcs).Option("missingkey=zero").Parse(string(src))
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", rel, err)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("render %s: %w", rel, err)
	}
	return buf.String(), nil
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
