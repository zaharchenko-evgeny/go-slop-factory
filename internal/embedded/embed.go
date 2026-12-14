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

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

//go:embed all:assets
var assets embed.FS

const templatesRoot = "assets/templates"

// AirStartupScript is the script Air runs after checkout, relative to the repository root. Air finds
// it in the repository, not in an env-config.
const AirStartupScript = ".air/cloud/startup.sh"

const airStartupAsset = "assets/air/startup.sh"

// TeamSetupScript is the one setup entry point of a team definition, beside factory.yaml. Every
// surface starts a target from it, and it works before a factory binary is installed.
const TeamSetupScript = "factory-setup.sh"

const teamSetupAsset = "assets/setup/factory-setup.sh"

// TeamSetupPath is where the team setup script of the definition in defDir lives.
func TeamSetupPath(defDir string) string {
	return filepath.Join(defDir, TeamSetupScript)
}

// AirStartupPath is where Air runs the startup script for a definition in defDir: the root of the
// git checkout that holds it, since Air runs the script from each repository root. The result keeps
// defDir's own form, absolute or relative.
func AirStartupPath(defDir string) string {
	abs, err := filepath.Abs(defDir)
	if err != nil {
		return filepath.Join(defDir, filepath.FromSlash(AirStartupScript))
	}
	root := abs
	for p := abs; ; p = filepath.Dir(p) {
		if _, err := os.Stat(filepath.Join(p, ".git")); err == nil {
			root = p
			break
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	up, err := filepath.Rel(abs, root)
	if err != nil {
		return filepath.Join(root, filepath.FromSlash(AirStartupScript))
	}
	return filepath.Join(defDir, up, filepath.FromSlash(AirStartupScript))
}

// SkillFiles returns every embedded skill file keyed by its path under the skills root,
// for example "factory-setup/SKILL.md".
func SkillFiles() (map[string][]byte, error) {
	return runtimekit.EmbeddedSkillFiles()
}

// InstallSkillsTo writes the embedded skills into destDir/<relDir>, for example
// destDir/.claude/skills/factory-setup/SKILL.md. It rejects empty, absolute, or escaping
// relative paths, overwrites existing copies, and returns the written paths in sorted order.
func InstallSkillsTo(relDir, destDir string) ([]string, error) {
	cleaned := filepath.Clean(relDir)
	if relDir == "" || cleaned == "." || cleaned == ".." || filepath.IsAbs(relDir) || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("install skills: invalid skill dir %q", relDir)
	}
	files, err := SkillFiles()
	if err != nil {
		return nil, err
	}
	rels := sortedKeys(files)
	written := make([]string, 0, len(rels))
	for _, rel := range rels {
		p := filepath.Join(destDir, cleaned, filepath.FromSlash(rel))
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
// and surface default to "github" and "local". It always scaffolds the executable team setup
// script in destDir, and an Air surface also scaffolds .air/cloud/startup.sh in the repository root
// that holds destDir, which hands over to the team script. It refuses to overwrite existing files,
// and it writes nothing unless every target path is free. It returns the paths it wrote.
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
		perm os.FileMode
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
		outs = append(outs, output{dest: filepath.Join(destDir, filepath.FromSlash(strings.TrimPrefix(p, root+"/"))), body: buf.Bytes(), perm: 0o644})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("render template %s: %w", templateName, err)
	}
	team, err := assets.ReadFile(teamSetupAsset)
	if err != nil {
		return nil, fmt.Errorf("read team setup script: %w", err)
	}
	outs = append(outs, output{dest: TeamSetupPath(destDir), body: team, perm: 0o755})
	if surface == "air" {
		raw, err := assets.ReadFile(airStartupAsset)
		if err != nil {
			return nil, fmt.Errorf("read air startup script: %w", err)
		}
		outs = append(outs, output{dest: AirStartupPath(destDir), body: raw, perm: 0o755})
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
		if err := os.WriteFile(o.dest, o.body, o.perm); err != nil {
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
