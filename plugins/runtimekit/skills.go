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

func skillPath(def core.Definition, name string, spec SkillSpec) (string, error) {
	if spec.Path == "" {
		return "", fmt.Errorf("skill %q has no local path (source %q is not fetched here)", name, spec.Source)
	}
	return core.SafeJoin(def.Dir, spec.Path)
}

// checkDigest verifies want (when set) against the content of root, naming the skill on failure.
func checkDigest(name, root, want string) error {
	if want == "" {
		return nil
	}
	got, err := HashPath(root)
	if err != nil {
		return fmt.Errorf("skill %q: %w", name, err)
	}
	want = strings.ToLower(strings.TrimPrefix(want, "sha256:"))
	if got != want {
		return fmt.Errorf("skill %q: sha256 mismatch: got %s, want %s", name, got, want)
	}
	return nil
}

func verifySkill(def core.Definition, name string, spec SkillSpec) error {
	if spec.SHA256 == "" {
		return nil
	}
	p, err := skillPath(def, name, spec)
	if err != nil {
		return err
	}
	return checkDigest(name, p, spec.SHA256)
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
		if err := verifySkill(def, n, d.Skills[n]); err != nil {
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

// copyCachedSkill copies the pinned external skill from <cacheDir>/<name> to dst after checking its checksum.
func copyCachedSkill(cacheDir, name string, spec SkillSpec, dst string) error {
	cached := filepath.Join(cacheDir, name)
	if _, err := os.Stat(cached); err != nil {
		return fmt.Errorf("skill %q: not in cache %s", name, cacheDir)
	}
	if err := checkDigest(name, cached, spec.SHA256); err != nil {
		return err
	}
	return copyTree(cached, dst)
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

// WriteEmbeddedSkills writes every embedded skill in embeddedFS into destDir/<skill>/.
func WriteEmbeddedSkills(destDir string, embeddedFS map[string][]byte) error {
	if len(embeddedFS) == 0 {
		return nil
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	names, _ := embeddedSkillNames(embeddedFS)
	for _, name := range names {
		if strings.ContainsAny(name, `/\`) || name == ".." || name == "." {
			return fmt.Errorf("invalid skill name %q", name)
		}
		dst := filepath.Join(destDir, name)
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
		if err := writeEmbeddedSkill(dst, name, embeddedFS); err != nil {
			return err
		}
	}
	return nil
}

// SkillPath is one skill a role uses: its name and the absolute path of its SKILL.md.
type SkillPath struct {
	Name string
	Path string
}

// ResolveSkills returns the absolute SKILL.md path of every skill a role uses, copying nothing: a
// definition skill resolves in the definition directory, a source skill in cacheDir, and an embedded
// skill (already written to embeddedDir) in embeddedDir. Every declared sha256 is verified first, so
// a tampered skill fails the run before the agent starts. An empty roleName resolves the defaults
// and embedded skills, which is what a roleless scripted node gets.
func ResolveSkills(def core.Definition, roleName, cacheDir, embeddedDir string, embeddedFS map[string][]byte) ([]SkillPath, error) {
	d := Config(def)
	role, ok := d.Roles[roleName]
	if !ok && roleName != "" {
		return nil, fmt.Errorf("unknown role %q", roleName)
	}
	embeddedNames, embedded := embeddedSkillNames(embeddedFS)
	out := make([]SkillPath, 0, len(embeddedNames)+len(d.Defaults.Skills)+len(role.Skills))
	for _, name := range dedupe(embeddedNames, d.Defaults.Skills, role.Skills) {
		spec, declared := d.Skills[name]
		var root string
		switch {
		case declared && spec.Path != "":
			p, err := core.SafeJoin(def.Dir, spec.Path)
			if err != nil {
				return nil, fmt.Errorf("skill %q: %w", name, err)
			}
			root = p
		case declared && spec.Source != "":
			if cacheDir == "" {
				return nil, fmt.Errorf("skill %q: source skill needs a cache directory", name)
			}
			root = filepath.Join(cacheDir, name)
			if _, err := os.Stat(root); err != nil {
				return nil, fmt.Errorf("skill %q: not in cache %s", name, cacheDir)
			}
		case embedded[name]:
			root = filepath.Join(embeddedDir, name)
		default:
			return nil, fmt.Errorf("skill %q is not defined", name)
		}
		if err := checkDigest(name, root, spec.SHA256); err != nil {
			return nil, err
		}
		file, err := skillFile(name, root)
		if err != nil {
			return nil, err
		}
		abs, err := filepath.Abs(file)
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", name, err)
		}
		out = append(out, SkillPath{Name: name, Path: abs})
	}
	return out, nil
}

// skillFile returns the SKILL.md of a skill root, or the root itself when the skill is one file.
func skillFile(name, root string) (string, error) {
	info, err := os.Stat(root)
	if err != nil {
		return "", fmt.Errorf("skill %q: %w", name, err)
	}
	if !info.IsDir() {
		return root, nil
	}
	file := filepath.Join(root, "SKILL.md")
	if _, err := os.Stat(file); err != nil {
		return "", fmt.Errorf("skill %q: %w", name, err)
	}
	return file, nil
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
			if spec.Path == "" && spec.Source != "" && cacheDir != "" {
				if err := copyCachedSkill(cacheDir, name, spec, dst); err != nil {
					return "", err
				}
				continue
			}
			if err := verifySkill(def, name, spec); err != nil {
				return "", err
			}
			src, err := skillPath(def, name, spec)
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
