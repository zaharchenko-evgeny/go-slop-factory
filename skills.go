package slopfactory

import (
	"embed"
	"io/fs"
)

//go:embed .agents/skills/factory-deploy .agents/skills/factory-orchestrator .agents/skills/factory-setup .agents/skills/factory-step .agents/skills/factory-troubleshoot
var rawSkillsFS embed.FS

// SkillsFS returns the bundled agent skills rooted at .agents/skills.
func SkillsFS() (fs.FS, error) {
	return fs.Sub(rawSkillsFS, ".agents/skills")
}
