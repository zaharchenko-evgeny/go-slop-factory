package runtimekit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func withSkills(def core.Definition, skills map[string]SkillSpec, roleSkills ...string) core.Definition {
	def.Factory = Set(def.Factory, Declared{Skills: skills, Roles: map[string]RoleSpec{"dev": {Skills: roleSkills}}})
	return def
}

func hashOf(t *testing.T, p string) string {
	t.Helper()
	sum, err := HashPath(p)
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func TestResolveSkillsReadsCheckedInSkillsInPlace(t *testing.T) {
	def := newDef(t)
	write(t, def.Dir, "skills/gates/SKILL.md", "Run gates.sh beside this file; see ../shared/notes.md.")
	write(t, def.Dir, "skills/gates/gates.sh", "echo ok")
	write(t, def.Dir, "skills/shared/notes.md", "notes")
	write(t, def.Dir, "skills/loose/SKILL.md", "no pin")
	def = withSkills(def, map[string]SkillSpec{
		"gates": {Path: "skills/gates", SHA256: hashOf(t, filepath.Join(def.Dir, "skills/gates"))},
		"loose": {Path: "skills/loose"},
	}, "gates", "loose")

	skills, err := ResolveSkills(def, "dev", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []Skill{
		{Name: "gates", Path: filepath.Join(def.Dir, "skills/gates/SKILL.md")},
		{Name: "loose", Path: filepath.Join(def.Dir, "skills/loose/SKILL.md")},
	}
	if len(skills) != len(want) || skills[0] != want[0] || skills[1] != want[1] {
		t.Fatalf("skills = %v, want %v", skills, want)
	}
	for _, rel := range []string{"gates.sh", "../shared/notes.md"} {
		if _, err := os.Stat(filepath.Join(filepath.Dir(skills[0].Path), rel)); err != nil {
			t.Fatalf("relative reference %s from the skill does not resolve: %v", rel, err)
		}
	}

	write(t, def.Dir, "skills/gates/gates.sh", "echo tampered")
	if _, err := ResolveSkills(def, "dev", ""); err == nil || !strings.Contains(err.Error(), `skill "gates": sha256 mismatch`) {
		t.Fatalf("want a mismatch naming the skill, got %v", err)
	}
}

func TestResolveSkillsReadsSourceSkillsFromTheCache(t *testing.T) {
	cache := t.TempDir()
	write(t, cache, "ext/SKILL.md", "external")
	sum := hashOf(t, filepath.Join(cache, "ext"))
	def := withSkills(newDef(t), map[string]SkillSpec{"ext": {Source: "github.com/o/skills//ext", SHA256: sum}}, "ext")

	skills, err := ResolveSkills(def, "dev", cache)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cache, "ext", "SKILL.md"); len(skills) != 1 || skills[0].Path != want {
		t.Fatalf("skills = %v, want the cache path %s", skills, want)
	}
	if _, err := ResolveSkills(def, "dev", t.TempDir()); err == nil || !strings.Contains(err.Error(), `skill "ext"`) {
		t.Fatalf("want a missing cache entry naming the skill, got %v", err)
	}
	write(t, cache, "ext/SKILL.md", "tampered")
	if _, err := ResolveSkills(def, "dev", cache); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("want a cache mismatch, got %v", err)
	}
}
