package runtimekit

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Tool is a tool bundle resolved from the definition. Dir is the definition directory, which
// resolves Script.
type Tool struct {
	Name string   `json:"name"`
	Spec ToolSpec `json:"spec"`
	Dir  string   `json:"-"`
}

type packageToolSpec struct {
	UV  []string `yaml:"uv" json:"uv"`
	NPM []string `yaml:"npm" json:"npm"`
}

// ResolveTools returns the ordered, deduped tools of defaults + environment + agent + the harness's
// default tool. An entry in tools with the same name replaces a default spec.
func ResolveTools(def core.Definition, envName, agentName string, agent Agent) []Tool {
	d := Config(def)
	var names []string
	names = append(names, d.Defaults.Tools...)
	if env, ok := def.Factory.Environments[envName]; ok {
		names = append(names, env.Tools...)
	}
	if ag, ok := d.Agents[agentName]; ok {
		names = append(names, ag.Tools...)
	}
	defaultName, defaultSpec := agentDefaultTool(agent)
	if defaultName != "" {
		names = append(names, defaultName)
	}
	var out []Tool
	for _, n := range dedupe(names) {
		spec, ok := d.Tools[n]
		if !ok && n == defaultName {
			spec, ok = defaultSpec, true
		}
		if ok {
			out = append(out, Tool{Name: n, Spec: spec, Dir: def.Dir})
		}
	}
	return out
}

// EnvAgents returns the sorted agents whose workflow nodes run in envName. An agent the definition
// does not declare is dropped.
func EnvAgents(def core.Definition, envName string) []string {
	d := Config(def)
	var agents []string
	for _, name := range slices.Sorted(maps.Keys(def.Workflow.Nodes)) {
		node := def.Workflow.Nodes[name]
		if !slices.Contains(def.Workflow.EffectiveEnvironments(node, def.Factory.Environments), envName) {
			continue
		}
		if _, ok := d.Agents[node.Agent]; ok {
			agents = append(agents, node.Agent)
		}
	}
	out := dedupe(agents)
	slices.Sort(out)
	return out
}

// EnvRoles returns the sorted roles that run in envName: the environment's standalone roles and the
// roles of the agents whose workflow nodes run there. A role the definition does not declare is
// dropped.
func EnvRoles(def core.Definition, envName string) []string {
	d := Config(def)
	roles := append([]string(nil), def.Factory.Environments[envName].Roles...)
	for _, name := range slices.Sorted(maps.Keys(def.Workflow.Nodes)) {
		node := def.Workflow.Nodes[name]
		if !slices.Contains(def.Workflow.EffectiveEnvironments(node, def.Factory.Environments), envName) {
			continue
		}
		roles = append(roles, d.Agents[node.Agent].Role)
	}
	var out []string
	for _, role := range dedupe(roles) {
		if _, ok := d.Roles[role]; ok {
			out = append(out, role)
		}
	}
	slices.Sort(out)
	return out
}

// EnvTools returns the ordered, deduped tools a run in envName may install: the defaults, the
// environment's tools, and the tools of every agent that runs there.
func EnvTools(def core.Definition, envName string) []Tool {
	out := ResolveTools(def, envName, "", nil)
	seen := make(map[string]bool, len(out))
	for _, t := range out {
		seen[t.Name] = true
	}
	for _, agentName := range EnvAgents(def, envName) {
		for _, t := range ResolveTools(def, envName, agentName, nil) {
			if !seen[t.Name] {
				seen[t.Name] = true
				out = append(out, t)
			}
		}
	}
	return out
}

// agentDefaultTool returns the tool the agent installs for itself; empty when it provides none.
func agentDefaultTool(agent Agent) (string, ToolSpec) {
	tp, ok := agent.(ToolProvider)
	if !ok || agent == nil {
		return "", ToolSpec{}
	}
	name, spec := tp.DefaultTool()
	if name == "" {
		return "", ToolSpec{}
	}
	return name, spec
}

// toolHash returns a deterministic 16-hex-char hash of one tool spec, including any Script content.
func toolHash(t Tool) string {
	h := sha256.New()
	b, _ := json.Marshal(t.Spec)
	h.Write(b)
	if t.Spec.Script != "" {
		if p, err := core.SafeJoin(t.Dir, t.Spec.Script); err == nil {
			if sb, err := os.ReadFile(p); err == nil {
				h.Write(sb)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// toolDir is the install dir of one tool under root: <root>/<name>/<tool hash>.
func toolDir(root string, t Tool) string { return filepath.Join(root, t.Name, toolHash(t)) }

// ToolsHash returns one hash over the tools' names, specs and script contents, so an image tag that
// bakes them changes whenever the tools it installs change.
func ToolsHash(tools []Tool) string {
	h := sha256.New()
	for _, t := range tools {
		fmt.Fprintf(h, "%s=%s\n", t.Name, toolHash(t))
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// MissingTools returns the names of the tools with no ready marker under root, so a run with no
// network can name what its target lacks instead of failing on a download.
func MissingTools(root string, tools []Tool) []string {
	var out []string
	for _, t := range tools {
		if _, err := os.Stat(filepath.Join(toolDir(root, t), ".ready")); err != nil {
			out = append(out, t.Name)
		}
	}
	return out
}

// EnsureTools installs each tool into <root>/<tool>/<tool hash>/ once and returns each tool's bin
// directory. A script tool runs in workDir, so a run measures its own workspace.
// shortcut: no cross-process lock, concurrent first runs may duplicate work; add flock if that bites.
func EnsureTools(ctx context.Context, root string, tools []Tool, workDir string) ([]string, error) {
	bins := make([]string, 0, len(tools))
	for _, t := range tools {
		binDir, err := ensureTool(ctx, root, t, workDir)
		if err != nil {
			return nil, err
		}
		bins = append(bins, binDir)
	}
	return bins, nil
}

func ensureTool(ctx context.Context, root string, t Tool, workDir string) (string, error) {
	if t.Name == "" || t.Name == "." || t.Name == ".." || strings.ContainsAny(t.Name, `/\`) {
		return "", fmt.Errorf("invalid tool name %q", t.Name)
	}
	dir := toolDir(root, t)
	binDir := filepath.Join(dir, "bin")
	// The marker outlives the workspace it was written from, so a script tool smokes the first
	// run's tree only. A tree-dependent gate does not belong in a script tool.
	if _, err := os.Stat(filepath.Join(dir, ".ready")); err == nil {
		return binDir, nil
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", err
	}
	env := append(os.Environ(), "FACTORY_TOOLS_BIN="+binDir, "UV_TOOL_BIN_DIR="+binDir)
	run := func(workDir string, name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir, cmd.Env = workDir, env
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	var pkgs packageToolSpec
	if err := t.Spec.Decode(&pkgs); err != nil {
		return "", fmt.Errorf("tool %q: %w", t.Name, err)
	}
	for _, pkg := range pkgs.UV {
		if err := run(dir, "uv", "tool", "install", pkg); err != nil {
			return "", err
		}
	}
	for _, pkg := range pkgs.NPM {
		if err := run(dir, "npm", "install", "-g", "--prefix", dir, pkg); err != nil {
			return "", err
		}
	}
	for _, b := range t.Spec.Bin {
		if err := installBin(ctx, b, binDir); err != nil {
			return "", fmt.Errorf("tool %s: %w", t.Name, err)
		}
	}
	if t.Spec.Script != "" {
		p, err := core.SafeJoin(t.Dir, t.Spec.Script)
		if err != nil {
			return "", err
		}
		if err := run(workDir, "sh", p); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".ready"), nil, 0o644); err != nil {
		return "", err
	}
	return binDir, nil
}

// ListDownloadHosts returns the sorted, deduped download hosts of the tools' bin specs, for the
// Air and sandbox network allowlists.
func ListDownloadHosts(tools []Tool) []string {
	seen := make(map[string]bool, len(tools))
	var hosts []string
	add := func(raw string) {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || seen[u.Hostname()] {
			return
		}
		seen[u.Hostname()] = true
		hosts = append(hosts, u.Hostname())
	}
	for _, t := range tools {
		for _, b := range t.Spec.Bin {
			add(b.URL)
			for _, raw := range b.URLs {
				add(raw)
			}
		}
	}
	slices.Sort(hosts)
	return hosts
}

func fetch(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "file" {
		return os.ReadFile(u.Path)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", rawURL, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func installBin(ctx context.Context, b BinToolSpec, binDir string) error {
	if b.Name == "" || strings.ContainsAny(b.Name, `/\`) {
		return fmt.Errorf("invalid bin name %q", b.Name)
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	want := strings.ToLower(b.SHA256[platform])
	if want == "" {
		return fmt.Errorf("bin %s: no sha256 for %s", b.Name, platform)
	}
	rawURL := b.URLs[platform]
	if rawURL == "" {
		rawURL = b.URL
	}
	if rawURL == "" {
		return fmt.Errorf("bin %s: no url for %s", b.Name, platform)
	}
	data, err := fetch(ctx, rawURL)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != want {
		return fmt.Errorf("bin %s: sha256 mismatch: got %s, want %s", b.Name, got, want)
	}
	if b.Member != "" {
		if data, err = extractTarGz(data, b.Member); err != nil {
			return fmt.Errorf("bin %s: %w", b.Name, err)
		}
	}
	tmp, err := os.CreateTemp(binDir, ".dl-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(binDir, b.Name))
}

func extractTarGz(data []byte, member string) ([]byte, error) {
	gz, err := gzip.NewReader(strings.NewReader(string(data)))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("member %q not found", member)
		}
		if err != nil {
			return nil, err
		}
		if path.Clean(h.Name) == path.Clean(member) {
			return io.ReadAll(tr)
		}
	}
}
