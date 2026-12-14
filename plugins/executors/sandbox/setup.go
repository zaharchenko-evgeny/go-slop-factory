package sandbox

import (
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// execCommandArgs builds the command argv after the sandbox target name in `sbx exec`,
// sourcing envFile when set and applying setupDirs, then pathDir, first on PATH.
func execCommandArgs(cmd runtimekit.AgentCmd, envFile string, setupDirs []string, pathDir string) []string {
	dirs := append(setupDirs[:len(setupDirs):len(setupDirs)], pathDir)
	if envFile == "" {
		return common.WrapPrompt(cmd, dirs...)
	}
	tail := `exec "$@"`
	if cmd.PromptFile != "" {
		tail = `exec "$@" < "$p"`
	}
	if prologue := common.PathPrologue(dirs...); prologue != "" {
		tail = "{ " + prologue + tail + "; }"
	}
	if cmd.PromptFile != "" {
		out := []string{"sh", "-c", `e="$1"; p="$2"; shift 2; . "$e" && ` + tail, "sh", envFile, cmd.PromptFile, cmd.Binary}
		return append(out, cmd.Args...)
	}
	out := []string{"sh", "-c", `e="$1"; shift; . "$e" && ` + tail, "sh", envFile, cmd.Binary}
	return append(out, cmd.Args...)
}
