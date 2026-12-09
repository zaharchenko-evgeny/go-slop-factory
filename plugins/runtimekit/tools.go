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
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

type namedTool struct {
	Name string        `json:"name"`
	Spec core.ToolSpec `json:"spec"`
}

type packageToolSpec struct {
	UV  []string `yaml:"uv" json:"uv"`
	NPM []string `yaml:"npm" json:"npm"`
}

// resolveTools returns the ordered, deduped tools of defaults + environment + role.
func resolveTools(def core.Definition, envName, roleName string) []namedTool {
	var names []string
	names = append(names, def.Factory.Defaults.Tools...)
	if env, ok := def.Factory.Environments[envName]; ok {
		names = append(names, env.Tools...)
	}
	if role, ok := def.Factory.Roles[roleName]; ok {
		names = append(names, role.Tools...)
	}
	var out []namedTool
	for _, n := range dedupe(names) {
		if spec, ok := def.Factory.Tools[n]; ok {
			out = append(out, namedTool{n, spec})
		}
	}
	return out
}

// ToolsHash returns a deterministic 16-hex-char hash of the resolved tool specs
// (including the content of any Script file).
func ToolsHash(def core.Definition, envName, roleName string) string {
	h := sha256.New()
	for _, t := range resolveTools(def, envName, roleName) {
		b, _ := json.Marshal(t)
		h.Write(b)
		if t.Spec.Script != "" {
			if p, err := safeJoin(def.Dir, t.Spec.Script); err == nil {
				if sb, err := os.ReadFile(p); err == nil {
					h.Write(sb)
				}
			}
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// EnsureHostTools installs the resolved tools into <toolsBaseDir>/<hash>/bin once.
// shortcut: no cross-process lock, concurrent first runs may duplicate work; add flock if that bites.
func EnsureHostTools(ctx context.Context, def core.Definition, envName, roleName, toolsBaseDir string) (string, error) {
	root := filepath.Join(toolsBaseDir, ToolsHash(def, envName, roleName))
	binDir := filepath.Join(root, "bin")
	marker := filepath.Join(root, ".ready")
	if _, err := os.Stat(marker); err == nil {
		return binDir, nil
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", err
	}
	env := append(os.Environ(), "FACTORY_TOOLS_BIN="+binDir, "UV_TOOL_BIN_DIR="+binDir)
	run := func(dir string, name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir, cmd.Env = dir, env
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	for _, t := range resolveTools(def, envName, roleName) {
		var pkgs packageToolSpec
		if err := t.Spec.Decode(&pkgs); err != nil {
			return "", fmt.Errorf("tool %q: %w", t.Name, err)
		}
		for _, pkg := range pkgs.UV {
			if err := run(root, "uv", "tool", "install", pkg); err != nil {
				return "", err
			}
		}
		for _, pkg := range pkgs.NPM {
			if err := run(root, "npm", "install", "-g", "--prefix", root, pkg); err != nil {
				return "", err
			}
		}
		for _, b := range t.Spec.Bin {
			if err := installBin(ctx, b, binDir); err != nil {
				return "", fmt.Errorf("tool %s: %w", t.Name, err)
			}
		}
		if t.Spec.Script != "" {
			p, err := safeJoin(def.Dir, t.Spec.Script)
			if err != nil {
				return "", err
			}
			if err := run(def.Dir, "sh", p); err != nil {
				return "", err
			}
		}
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		return "", err
	}
	return binDir, nil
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

func installBin(ctx context.Context, b core.BinToolSpec, binDir string) error {
	if b.Name == "" || strings.ContainsAny(b.Name, `/\`) {
		return fmt.Errorf("invalid bin name %q", b.Name)
	}
	want := strings.ToLower(b.SHA256[runtime.GOOS+"/"+runtime.GOARCH])
	if want == "" {
		return fmt.Errorf("bin %s: no sha256 for %s/%s", b.Name, runtime.GOOS, runtime.GOARCH)
	}
	data, err := fetch(ctx, b.URL)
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
