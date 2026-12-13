package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

const defaultEnvTemplateTTL = 24 * time.Hour

type builtEnvTemplate struct {
	tag       string
	createdAt time.Time
}

type sbxTemplate struct {
	ID         string    `json:"id"`
	Repository string    `json:"repository"`
	Tag        string    `json:"tag"`
	CreatedAt  time.Time `json:"created_at"`
}

func (e *Executor) nowTime() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}

func (e *Executor) envLock(key string) *sync.Mutex {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.envLocks == nil {
		e.envLocks = map[string]*sync.Mutex{}
	}
	l := e.envLocks[key]
	if l == nil {
		l = &sync.Mutex{}
		e.envLocks[key] = l
	}
	return l
}

func (e *Executor) envTemplateTTL() time.Duration {
	if e.cfg.EnvTemplateTTL == "" {
		return defaultEnvTemplateTTL
	}
	d, err := time.ParseDuration(e.cfg.EnvTemplateTTL)
	if err != nil {
		return defaultEnvTemplateTTL
	}
	return d
}

func (e *Executor) listTemplates(ctx context.Context) ([]sbxTemplate, bool) {
	res, err := e.sbx(ctx, "template", "ls", "--all", "--json")
	if err != nil || strings.TrimSpace(res.Stdout) == "" {
		return nil, false
	}
	var out []sbxTemplate
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		return nil, false
	}
	return out, true
}

func repoMatches(got, want string) bool {
	return got == want || got == "docker.io/library/"+want
}

func (e *Executor) pruneOldTemplates(ctx context.Context, repo, keepTag string) {
	templates, ok := e.listTemplates(ctx)
	if ok {
		for _, t := range templates {
			if repoMatches(t.Repository, repo) && t.Tag != "" && t.Tag != keepTag {
				_, _ = e.sbx(ctx, "template", "rm", "-f", t.Repository+":"+t.Tag)
			}
		}
	}
	_, _ = e.sbx(ctx, "template", "prune", "--force")
}

func hashBuildContext(dockerfilePath string) (string, error) {
	ctxDir := filepath.Dir(dockerfilePath)
	type fileEntry struct {
		rel  string
		path string
		mode fs.FileMode
	}
	var entries []fileEntry
	sawDockerfile := false
	cleanDF := filepath.Clean(dockerfilePath)

	err := filepath.WalkDir(ctxDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != ctxDir && d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(ctxDir, p)
		if err != nil {
			return err
		}
		if filepath.Clean(p) == cleanDF {
			sawDockerfile = true
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entries = append(entries, fileEntry{rel: filepath.ToSlash(rel), path: p, mode: info.Mode()})
		return nil
	})
	if err != nil {
		return "", err
	}
	if !sawDockerfile {
		info, err := os.Stat(cleanDF)
		if err != nil {
			return "", err
		}
		entries = append(entries, fileEntry{rel: "__dockerfile__", path: cleanDF, mode: info.Mode()})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })

	h := sha256.New()
	for _, ent := range entries {
		fmt.Fprintf(h, "%s\x00%o\x00", ent.rel, ent.mode)
		f, err := os.Open(ent.path)
		if err != nil {
			return "", err
		}
		_, copyErr := io.Copy(h, f)
		_ = f.Close()
		if copyErr != nil {
			return "", copyErr
		}
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:12], nil
}

// hashEnvSpec hashes an environment's template inputs. The setup script's content stands in for its
// path, so an edited script rebuilds the template and a moved one does not.
func hashEnvSpec(baseTag, envName string, env core.EnvironmentSpec, setupContent string) string {
	h := sha256.New()
	fmt.Fprintf(h, "base=%s\nenv=%s\nsetup=%s\n", baseTag, envName, setupContent)
	for _, r := range env.Repos {
		fmt.Fprintf(h, "repo=%s|%s|%s|%t|%s\n", r.Name, r.URL, r.Branch, r.Write, strings.Join(r.Sparse, ","))
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// setupScriptContent returns the environment's setup script content, empty when it declares none.
func setupScriptContent(spec runtimekit.WorkspaceSpec) (string, error) {
	p := common.SetupScriptPath(spec.DefinitionDir, spec)
	if p == "" {
		return "", nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("read environment setup script: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// ensureEnvTemplate builds and caches a per-environment template layered on top of baseTag so task
// sandboxes share cloned repos and dependency caches via read-only EROFS layers.
func (e *Executor) ensureEnvTemplate(ctx context.Context, baseTag, basePull string, entry common.Entry, ws runtimekit.Workspace, envFile string) (string, string, error) {
	if !e.cfg.EnvTemplates || !e.cfg.ContainerCheckout() || entry.Spec.EnvironmentName == "" ||
		(len(entry.Spec.Environment.Repos) == 0 && strings.TrimSpace(entry.Spec.Environment.Setup) == "") {
		return baseTag, basePull, nil
	}

	envKey := entry.Spec.EnvironmentName
	lock := e.envLock(envKey)
	lock.Lock()
	defer lock.Unlock()

	setupContent, readErr := setupScriptContent(entry.Spec)
	if readErr != nil {
		return baseTag, basePull, readErr
	}
	envHash := hashEnvSpec(baseTag, envKey, entry.Spec.Environment, setupContent)
	envRepo := "factory-" + common.Sanitize(strings.ToLower(e.name)) + "-env-" + common.Sanitize(strings.ToLower(envKey))
	envTag := envRepo + ":" + envHash
	ttl := e.envTemplateTTL()

	e.mu.Lock()
	cached, hasCached := e.builtEnvs[envRepo]
	e.mu.Unlock()
	if hasCached && cached.tag == envTag && (ttl == 0 || e.nowTime().Sub(cached.createdAt) < ttl) {
		return envTag, "never", nil
	}

	if templates, ok := e.listTemplates(ctx); ok {
		for _, t := range templates {
			if repoMatches(t.Repository, envRepo) && t.Tag == envHash {
				if ttl == 0 || t.CreatedAt.IsZero() || e.nowTime().Sub(t.CreatedAt) < ttl {
					e.mu.Lock()
					if e.builtEnvs == nil {
						e.builtEnvs = map[string]builtEnvTemplate{}
					}
					e.builtEnvs[envRepo] = builtEnvTemplate{tag: envTag, createdAt: t.CreatedAt}
					e.mu.Unlock()
					return envTag, "never", nil
				}
			}
		}
	}

	if err := e.buildEnvTemplate(ctx, baseTag, basePull, envKey, envHash, envTag, entry, ws, envFile); err != nil {
		return "", "", err
	}

	e.mu.Lock()
	if e.builtEnvs == nil {
		e.builtEnvs = map[string]builtEnvTemplate{}
	}
	e.builtEnvs[envRepo] = builtEnvTemplate{tag: envTag, createdAt: e.nowTime()}
	e.mu.Unlock()

	e.pruneOldTemplates(ctx, envRepo, envHash)
	return envTag, "never", nil
}

func (e *Executor) buildEnvTemplate(ctx context.Context, baseTag, basePull, envKey, envHash, envTag string, entry common.Entry, ws runtimekit.Workspace, envFile string) error {
	tmpDir, err := os.MkdirTemp("", "factory-envbuild-*")
	if err != nil {
		return fmt.Errorf("create env builder temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	_ = os.Chmod(tmpDir, 0o755)

	builderEnvFile := ""
	if envFile != "" {
		raw, err := os.ReadFile(envFile)
		if err != nil {
			return fmt.Errorf("read env file for env builder: %w", err)
		}
		builderEnvFile = filepath.Join(tmpDir, "env.sh")
		if err := os.WriteFile(builderEnvFile, raw, 0o600); err != nil {
			return fmt.Errorf("write env builder env.sh: %w", err)
		}
	}

	builderName := "factory-" + common.Sanitize(strings.ToLower(e.name)) + "-envbuild-" + common.Sanitize(strings.ToLower(envKey)) + "-" + envHash
	_, _ = e.sbx(ctx, "rm", "-f", builderName)
	defer func() {
		_, _ = e.sbx(context.WithoutCancel(ctx), "rm", "-f", builderName)
	}()

	args := []string{"create", "--name", builderName}
	args = append(args, templateFlags(baseTag, basePull)...)
	if e.cfg.CPUs > 0 {
		args = append(args, "--cpus", fmt.Sprint(e.cfg.CPUs))
	}
	if e.cfg.Memory != "" {
		args = append(args, "--memory", e.cfg.Memory)
	}
	args = append(args, "-e", "FACTORY_NAME="+e.name)
	policy := common.NetworkMode(entry.Spec, e.cfg.Config)
	if policy.Mode == "none" {
		args = append(args, "--deny-network", "**")
	}
	args = append(args, agent)
	// sbx requires the primary workspace to be read/write; tmpDir is ephemeral and deleted on return.
	args = append(args, tmpDir)
	if common.SetupScriptPath(entry.Spec.DefinitionDir, entry.Spec) != "" {
		// the bake runs the setup script by its host path, so the builder must see the definition
		args = append(args, entry.Spec.DefinitionDir+":ro")
	}

	if _, err := e.sbx(ctx, args...); err != nil {
		return fmt.Errorf("create env template builder %s: %w", builderName, err)
	}
	if policy.Mode == "allowlist" && len(policy.Allow) > 0 {
		if _, err := e.sbx(ctx, "policy", "allow", "network", "--sandbox", builderName, strings.Join(policy.Allow, ",")); err != nil {
			return fmt.Errorf("apply env template network policy %s: %w", builderName, err)
		}
	}

	bakeScript := common.ContainerEnvBakeScript(entry.Spec, ws)
	execArgs := []string{"exec", builderName, "sh", "-c"}
	if builderEnvFile != "" {
		execArgs = append(execArgs, `. "$1" && shift && sh -c "$1"`, "sh", builderEnvFile, bakeScript)
	} else {
		execArgs = append(execArgs, bakeScript)
	}
	if _, err := e.sbx(ctx, execArgs...); err != nil {
		return fmt.Errorf("bake env template %s: %w", envTag, err)
	}
	if _, err := e.sbx(ctx, "stop", builderName); err != nil {
		return fmt.Errorf("stop env template builder %s: %w", builderName, err)
	}
	if _, err := e.sbx(ctx, "template", "save", builderName, envTag); err != nil {
		return fmt.Errorf("save env template %s: %w", envTag, err)
	}
	return nil
}
