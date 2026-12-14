package runtimekit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func dedupe(lists ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range lists {
		for _, s := range l {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// HashPath returns the SHA256 of a file, or a deterministic hash over the sorted
// relative paths and contents of a directory.
func HashPath(p string) (string, error) {
	info, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if !info.IsDir() {
		b, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		h.Write(b)
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	var files []string
	err = filepath.WalkDir(p, func(f string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			rel, _ := filepath.Rel(p, f)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	for _, rel := range files {
		b, err := os.ReadFile(filepath.Join(p, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", rel, len(b))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Skill is a skill a run reads where it is: its name and the absolute path of its SKILL.md.
type Skill struct {
	Name string
	Path string
}

// skillSource returns where a declared skill lives, its path in the definition directory or
// cacheDir/<name> for a source skill, after checking its sha256 pin.
func skillSource(def core.Definition, cacheDir, name string, spec SkillSpec) (string, error) {
	var p string
	switch {
	case spec.Path != "":
		var err error
		if p, err = core.SafeJoin(def.Dir, spec.Path); err != nil {
			return "", fmt.Errorf("skill %q: %w", name, err)
		}
	case spec.Source != "" && cacheDir != "":
		p = filepath.Join(cacheDir, name)
	default:
		return "", fmt.Errorf("skill %q has no local path (source %q is not fetched here)", name, spec.Source)
	}
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("skill %q: %w", name, err)
	}
	if spec.SHA256 == "" {
		return p, nil
	}
	got, err := HashPath(p)
	if err != nil {
		return "", fmt.Errorf("skill %q: %w", name, err)
	}
	want := strings.ToLower(strings.TrimPrefix(spec.SHA256, "sha256:"))
	if got != want {
		return "", fmt.Errorf("skill %q: sha256 mismatch: got %s, want %s", name, got, want)
	}
	return p, nil
}

// ResolveSkills returns the role's skills, defaults first, where they already are: a path skill in
// the definition directory, so a file it references beside it stays reachable, and a source skill
// in cacheDir/<name>, outside every repository. It checks every sha256 pin and copies nothing.
func ResolveSkills(def core.Definition, roleName, cacheDir string) ([]Skill, error) {
	d := Config(def)
	role, ok := d.Roles[roleName]
	if !ok {
		return nil, fmt.Errorf("unknown role %q", roleName)
	}
	var out []Skill
	for _, name := range dedupe(d.Defaults.Skills, role.Skills) {
		spec, ok := d.Skills[name]
		if !ok {
			return nil, fmt.Errorf("skill %q is not defined", name)
		}
		p, err := skillSource(def, cacheDir, name, spec)
		if err != nil {
			return nil, err
		}
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			p = filepath.Join(p, "SKILL.md")
		}
		if p, err = filepath.Abs(p); err != nil {
			return nil, fmt.Errorf("skill %q: %w", name, err)
		}
		out = append(out, Skill{Name: name, Path: p})
	}
	return out, nil
}

// VerifySkillChecksums checks every skill that pins a SHA256.
func VerifySkillChecksums(def core.Definition) []error {
	d := Config(def)
	names := make([]string, 0, len(d.Skills))
	for n := range d.Skills {
		names = append(names, n)
	}
	sort.Strings(names)
	var errs []error
	for _, n := range names {
		if d.Skills[n].SHA256 == "" {
			continue
		}
		if _, err := skillSource(def, "", n, d.Skills[n]); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

func copyTree(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return copyFile(src, filepath.Join(dst, filepath.Base(src)))
	}
	return filepath.WalkDir(src, func(f string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, _ := filepath.Rel(src, f)
		return copyFile(f, filepath.Join(dst, rel))
	})
}

func embeddedSkillNames(embeddedFS map[string][]byte) ([]string, map[string]bool) {
	embedded := map[string]bool{}
	var names []string
	for k := range embeddedFS {
		name, _, _ := strings.Cut(path.Clean(k), "/")
		if name != "" && name != "." && name != ".." && !embedded[name] {
			embedded[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, embedded
}

func writeEmbeddedSkill(dst, name string, embeddedFS map[string][]byte) error {
	for k, b := range embeddedFS {
		n, rel, _ := strings.Cut(path.Clean(k), "/")
		if n != name || rel == "" {
			continue
		}
		if strings.HasPrefix(rel, "../") {
			return fmt.Errorf("embedded skill path %q escapes", k)
		}
		out := filepath.Join(dst, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(out, b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// WriteEmbeddedSkills writes every embedded skill in embeddedFS into destDir/<skill>/ and returns
// the skills it wrote.
func WriteEmbeddedSkills(destDir string, embeddedFS map[string][]byte) ([]Skill, error) {
	if len(embeddedFS) == 0 {
		return nil, nil
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, err
	}
	names, _ := embeddedSkillNames(embeddedFS)
	var out []Skill
	for _, name := range names {
		if strings.ContainsAny(name, `/\`) || name == ".." || name == "." {
			return nil, fmt.Errorf("invalid skill name %q", name)
		}
		dst := filepath.Join(destDir, name)
		if err := os.RemoveAll(dst); err != nil {
			return nil, err
		}
		if err := writeEmbeddedSkill(dst, name, embeddedFS); err != nil {
			return nil, err
		}
		out = append(out, Skill{Name: name, Path: filepath.Join(dst, "SKILL.md")})
	}
	return out, nil
}

// MaterializeSkills copies the role's skills into destDir/<skill>/ and returns destDir. An empty
// roleName installs only the defaults and embedded skills.
// embeddedFS maps "<skill>/<relative file>" to contents; embedded skills come first.
// cacheDir is where pinned external skills (Source without Path) are expected as <cacheDir>/<skill>.
func MaterializeSkills(def core.Definition, roleName string, cacheDir, destDir string, embeddedFS map[string][]byte) (string, error) {
	d := Config(def)
	role, ok := d.Roles[roleName]
	if !ok && roleName != "" {
		return "", fmt.Errorf("unknown role %q", roleName)
	}
	embeddedNames, embedded := embeddedSkillNames(embeddedFS)
	names := dedupe(embeddedNames, d.Defaults.Skills, role.Skills)

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}
	for _, name := range names {
		if strings.ContainsAny(name, `/\`) || name == ".." || name == "." {
			return "", fmt.Errorf("invalid skill name %q", name)
		}
		dst := filepath.Join(destDir, name)
		if err := os.RemoveAll(dst); err != nil {
			return "", err
		}
		if spec, ok := d.Skills[name]; ok {
			src, err := skillSource(def, cacheDir, name, spec)
			if err != nil {
				return "", err
			}
			if err := copyTree(src, dst); err != nil {
				return "", fmt.Errorf("skill %q: %w", name, err)
			}
			continue
		}
		if !embedded[name] {
			return "", fmt.Errorf("skill %q is not defined", name)
		}
		if err := writeEmbeddedSkill(dst, name, embeddedFS); err != nil {
			return "", err
		}
	}
	return destDir, nil
}
