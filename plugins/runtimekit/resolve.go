package runtimekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// DefinitionSubdir is the directory under a team repository root that holds a nested definition.
const DefinitionSubdir = "factory"

// TeamSetupScript is the one setup entry point of a target, beside factory.yaml: it installs the
// pinned engine and the environment's tools before any factory exists there.
const TeamSetupScript = "setup.sh"

// ResolveInput names the run to resolve and where its definition is trusted.
type ResolveInput struct {
	Environment string
	Node        string // workflow node; empty for an ad-hoc follow-up that names only an agent
	Agent       string // overrides the node's agent; empty uses the node's agent
	Harness     string // the hosting surface's default harness
	Executor    string // the executor the run uses, part of the resolved identity
	// ProjectRoot is the root under which this factory keeps its project checkouts and run
	// workspaces. A definition inside it is a copy from a project checkout, never trusted.
	ProjectRoot string
}

// Resolved is one run's inputs, resolved once before any workspace is prepared and passed through
// workspace preparation so no step rereads the working tree.
type Resolved struct {
	Repository       string           `json:"repository,omitempty"`        // team repository the definition comes from
	Revision         string           `json:"revision"`                    // trusted revision: the version of a copy, the checkout's commit, else the content hash
	Root             string           `json:"root"`                        // team checkout root holding the definition
	DefinitionDir    string           `json:"definition_dir"`              // trusted definition directory, or the copy of its version the run works from
	DefinitionSubdir string           `json:"definition_subdir,omitempty"` // "" for a root definition, "factory" for a nested one
	Hash             string           `json:"hash"`                        // identity of everything the run resolved
	Environment      string           `json:"environment"`
	Node             string           `json:"node,omitempty"`
	Agent            string           `json:"agent"`
	Role             string           `json:"role,omitempty"`
	Model            string           `json:"model,omitempty"`
	Harness          string           `json:"harness"`
	Executor         string           `json:"executor,omitempty"`
	Resources        *ResourceProfile `json:"resources,omitempty"`
	Tools            []Tool           `json:"tools,omitempty"`
	Skills           []string         `json:"skills,omitempty"`
}

// Resolve resolves a run's repository, trusted revision, definition directory, environment,
// agent, role, harness, tools and declared skills. It errors on an unknown environment, node,
// agent, role or harness, and on a definition with no trusted revision, so a run fails before an
// executor prepares a workspace or a harness builds a command.
func Resolve(ctx context.Context, def core.Definition, reg *core.Registry, in ResolveInput) (Resolved, error) {
	defDir, root, subdir, contentHash, revision, err := resolveTrustedDefinition(ctx, def, in.ProjectRoot)
	if err != nil {
		return Resolved{}, err
	}
	if err := Check(def); err != nil {
		return Resolved{}, err
	}
	if _, ok := def.Factory.Environments[in.Environment]; !ok {
		return Resolved{}, fmt.Errorf("unknown environment %q", in.Environment)
	}
	rk := Config(def)
	agentName := in.Agent
	if in.Node != "" {
		node, ok := def.Workflow.Nodes[in.Node]
		if !ok {
			return Resolved{}, fmt.Errorf("unknown node %q", in.Node)
		}
		if agentName == "" {
			agentName = node.Agent
		}
	}
	if agentName == "" {
		return Resolved{}, fmt.Errorf("environment %q: no agent to resolve", in.Environment)
	}
	agentSpec, ok := rk.Agents[agentName]
	if !ok {
		return Resolved{}, fmt.Errorf("unknown agent %q", agentName)
	}
	roleSpec, ok := rk.Roles[agentSpec.Role]
	if !ok && agentSpec.Role != "" {
		return Resolved{}, fmt.Errorf("agent %q: unknown role %q", agentName, agentSpec.Role)
	}
	harnessName := firstNonEmpty(agentSpec.Harness, in.Harness, rk.Defaults.Harness)
	if harnessName == "" || harnessName == HarnessHuman {
		return Resolved{}, fmt.Errorf("agent %q: harness %q runs no agent here", agentName, harnessName)
	}
	harness, ok := LookupAgent(reg, harnessName)
	if !ok {
		return Resolved{}, fmt.Errorf("agent %q: unknown harness %q", agentName, harnessName)
	}
	_, rp, hasRes, err := ResourceProfileOf(def, in.Environment)
	if err != nil {
		return Resolved{}, err
	}
	r := Resolved{
		Repository:       gitOut(ctx, root, "remote", "get-url", "origin"),
		Revision:         revision,
		Root:             root,
		DefinitionDir:    defDir,
		DefinitionSubdir: subdir,
		Environment:      in.Environment,
		Node:             in.Node,
		Agent:            agentName,
		Role:             agentSpec.Role,
		Model:            rk.ResolveModel(agentSpec.Model),
		Harness:          harnessName,
		Executor:         in.Executor,
		Tools:            ResolveTools(def, in.Environment, agentName, harness),
		Skills:           dedupe(rk.Defaults.Skills, roleSpec.Skills),
	}
	if hasRes {
		r.Resources = &rp
	}
	if r.Hash, err = resolveHash(def, r, contentHash, in.ProjectRoot, agentSpec, roleSpec); err != nil {
		return Resolved{}, err
	}
	return r, nil
}

func resolveTrustedDefinition(ctx context.Context, def core.Definition, projectRoot string) (defDir, root, subdir, contentHash, revision string, err error) {
	dir := def.Dir
	defDir, err = filepath.Abs(dir)
	if err != nil || dir == "" {
		return "", "", "", "", "", fmt.Errorf("resolve definition %q: no trusted revision", dir)
	}
	if _, err := os.Stat(filepath.Join(defDir, "factory.yaml")); err != nil {
		return "", "", "", "", "", fmt.Errorf("resolve definition %q: no trusted revision: %w", dir, err)
	}
	root, subdir = definitionRoot(defDir)
	if def.Home != "" {
		root, subdir = definitionRoot(def.Home)
	}
	if err := refuseProjectCopy(root, projectRoot); err != nil {
		return "", "", "", "", "", err
	}
	contentHash, err = definitionContentHash(defDir, def.Factory.WorkflowFiles())
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("hash definition %q: %w", dir, err)
	}
	if revision = def.Version; revision == "" {
		revision = firstNonEmpty(gitOut(ctx, root, "rev-parse", "HEAD"), contentHash)
	}
	return defDir, root, subdir, contentHash, revision, nil
}

// definitionRoot reports the team checkout root and the definition's subdirectory when the
// definition sits in a nested factory/ directory of a checkout.
func definitionRoot(defDir string) (root, subdir string) {
	parent := filepath.Dir(defDir)
	if filepath.Base(defDir) != DefinitionSubdir || !isCheckout(parent) {
		return defDir, ""
	}
	if _, err := os.Stat(filepath.Join(parent, "factory.yaml")); err == nil {
		return defDir, ""
	}
	return parent, DefinitionSubdir
}

func isCheckout(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func refuseProjectCopy(root, projectRoot string) error {
	if projectRoot == "" {
		return nil
	}
	ws, err := filepath.Abs(projectRoot)
	if err != nil {
		return fmt.Errorf("resolve project root %q: %w", projectRoot, err)
	}
	rel, err := filepath.Rel(ws, root)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("definition %q is inside the run's project workspace %q, so it is a project copy and not trusted", root, ws)
	}
	return nil
}

// definitionContentHash hashes the files that make up a definition, so an edit to it changes the
// run's identity.
func definitionContentHash(dir string, workflow []string) (string, error) {
	h := sha256.New()
	for _, name := range append([]string{"factory.yaml"}, workflow...) {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(raw))
		h.Write(raw)
	}
	for _, name := range []string{"roles", "skills"} {
		sum, err := HashPath(filepath.Join(dir, name))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%s\x00", name, sum)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// gitOut returns the trimmed output of a git command, or "" when git has no answer: a definition
// that is not a checkout has no revision and no repository.
func gitOut(ctx context.Context, dir string, args ...string) string {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var out strings.Builder
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return ""
	}
	return strings.TrimSpace(out.String())
}

// resolveHash folds the definition identity and everything the run resolved into one value. It
// leaves out the git revision: the content hash already covers a definition edit, and a commit
// elsewhere in the team repository does not change what the run resolved.
func resolveHash(def core.Definition, r Resolved, contentHash, projectRoot string, agentSpec AgentSpec, roleSpec RoleSpec) (string, error) {
	rk := Config(def)
	data, err := json.Marshal([]any{
		r.Repository, r.DefinitionDir, r.DefinitionSubdir, contentHash, projectRoot,
		r.Environment, r.Node, r.Agent, r.Role, r.Model, r.Harness, r.Executor,
		def.Workflow, agentSpec, roleSpec, rk.Defaults, rk.Executors[r.Executor],
		NodeSettings(def, r.Environment, r.Node), r.Tools, r.Skills, r.Resources,
	})
	if err != nil {
		return "", fmt.Errorf("encode resolved run: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
