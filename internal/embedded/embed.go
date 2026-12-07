// Package embedded ships the factory skills and definition templates inside the binary.
package embedded

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"text/template"
)

//go:embed all:assets
var assets embed.FS

const (
	skillsRoot    = "assets/skills"
	templatesRoot = "assets/templates"
)

// agentSkillDirs maps each harness to the project directory that holds its skills.
var agentSkillDirs = map[string]string{
	"claude": ".claude/skills",
	"codex":  ".codex/skills",
	"pi":     ".pi/skills",
	"junie":  ".junie/skills",
}

// SkillFiles returns every embedded skill file keyed by its path under the skills root,
// for example "factory-setup/SKILL.md".
func SkillFiles() (map[string][]byte, error) {
	out := map[string][]byte{}
	err := fs.WalkDir(assets, skillsRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := assets.ReadFile(p)
		if err != nil {
			return err
		}
		out[strings.TrimPrefix(p, skillsRoot+"/")] = data
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read embedded skills: %w", err)
	}
	return out, nil
}

// InstallSkills writes the embedded skills into destDir/<agent skills dir>, for example
// destDir/.claude/skills/factory-setup/SKILL.md for agent "claude". It overwrites existing
// copies and returns the written paths in sorted order.
func InstallSkills(agent, destDir string) ([]string, error) {
	dir, ok := agentSkillDirs[agent]
	if !ok {
		return nil, fmt.Errorf("install skills: unsupported agent %q (want one of %s)", agent, strings.Join(sortedKeys(agentSkillDirs), ", "))
	}
	files, err := SkillFiles()
	if err != nil {
		return nil, err
	}
	rels := sortedKeys(files)
	written := make([]string, 0, len(rels))
	for _, rel := range rels {
		p := filepath.Join(destDir, dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return written, fmt.Errorf("create skill dir: %w", err)
		}
		if err := os.WriteFile(p, files[rel], 0o644); err != nil {
			return written, fmt.Errorf("write skill %s: %w", rel, err)
		}
		written = append(written, p)
	}
	return written, nil
}

type templateData struct {
	Factory string
	Tracker string
	Surface string
}

// InitTemplate renders the named template (minimal or multi-repo) into destDir. Empty tracker
// and surface default to "github" and "local". It refuses to overwrite existing files, and it
// writes nothing unless every target path is free. It returns the written paths.
func InitTemplate(templateName, destDir, factoryName, tracker, surface string) ([]string, error) {
	root := path.Join(templatesRoot, templateName)
	if _, err := fs.Stat(assets, root); err != nil || templateName == "" {
		return nil, fmt.Errorf("unknown template %q", templateName)
	}
	if strings.TrimSpace(factoryName) == "" {
		return nil, fmt.Errorf("factory name is required")
	}
	if tracker == "" {
		tracker = "github"
	}
	if surface == "" {
		surface = "local"
	}
	data := templateData{Factory: factoryName, Tracker: tracker, Surface: surface}

	type output struct {
		dest string
		body []byte
	}
	var outs []output
	err := fs.WalkDir(assets, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := assets.ReadFile(p)
		if err != nil {
			return err
		}
		tmpl, err := template.New(p).Option("missingkey=error").Parse(string(raw))
		if err != nil {
			return fmt.Errorf("parse %s: %w", p, err)
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, data); err != nil {
			return fmt.Errorf("render %s: %w", p, err)
		}
		outs = append(outs, output{dest: filepath.Join(destDir, filepath.FromSlash(strings.TrimPrefix(p, root+"/"))), body: buf.Bytes()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("render template %s: %w", templateName, err)
	}
	for _, o := range outs {
		if _, err := os.Stat(o.dest); err == nil {
			return nil, fmt.Errorf("refusing to overwrite existing file %s", o.dest)
		}
	}
	written := make([]string, 0, len(outs))
	for _, o := range outs {
		if err := os.MkdirAll(filepath.Dir(o.dest), 0o755); err != nil {
			return written, fmt.Errorf("create dir: %w", err)
		}
		if err := os.WriteFile(o.dest, o.body, 0o644); err != nil {
			return written, fmt.Errorf("write %s: %w", o.dest, err)
		}
		written = append(written, o.dest)
	}
	return written, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
