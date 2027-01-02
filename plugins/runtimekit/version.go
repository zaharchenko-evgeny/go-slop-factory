package runtimekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// versionKeep is how long an unused copy of a definition stays.
const versionKeep = 7 * 24 * time.Hour

// SnapshotDefinition copies the files of def into a directory of its own under root and returns it, so
// that later edits do not reach a factory that works from the copy. exclude names paths that hold data
// rather than definition, such as a task directory. In a git checkout the copy holds the files that
// git does not ignore; elsewhere all of them.
func SnapshotDefinition(ctx context.Context, def core.Definition, root string, exclude []string) (string, error) {
	src := def.Dir
	files, err := definitionFiles(ctx, src, exclude)
	if err != nil {
		return "", fmt.Errorf("list the files of the definition %s: %w", src, err)
	}
	return writeVersion(root, def.HomeDir(), func(dir string) (string, error) {
		for _, rel := range files {
			if err := copyDefinitionFile(src, dir, rel); err != nil {
				return "", fmt.Errorf("copy the definition: %w", err)
			}
		}
		if def.Version != "" {
			return def.Version, nil
		}
		return WorkingVersion(ctx, src, exclude), nil
	})
}

// WorkingVersion names the state of the definition in dir: the commit that last changed it, with
// "-dirty" when files differ from that commit, else "" outside git.
func WorkingVersion(ctx context.Context, dir string, exclude []string) string {
	paths := definitionPaths(dir, exclude)
	commit := gitOut(ctx, dir, append([]string{"log", "-1", "--format=%h", "--abbrev=12"}, paths...)...)
	if commit == "" {
		return ""
	}
	if gitOut(ctx, dir, append([]string{"status", "--porcelain"}, paths...)...) != "" {
		commit += "-dirty"
	}
	return commit
}

// definitionPaths are the git arguments that select the files of the definition in dir.
func definitionPaths(dir string, exclude []string) []string {
	out := []string{"--", "."}
	for _, p := range exclude {
		if rel, ok := relativeTo(dir, p); ok {
			out = append(out, ":(exclude)"+filepath.ToSlash(rel))
		}
	}
	return out
}

// writeVersion fills a new directory under root, names it after its content and marks it as a copy of
// home. A copy that exists already is used again. fill returns the version, "" for none.
func writeVersion(root, home string, fill func(dir string) (string, error)) (string, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(root, "new-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	version, err := fill(tmp)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(tmp, "factory.yaml")); err != nil {
		return "", fmt.Errorf("the copy has no factory.yaml: %w", err)
	}
	if err := os.Remove(filepath.Join(tmp, core.VersionFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	sum, err := versionHash(tmp)
	if err != nil {
		return "", fmt.Errorf("hash the definition: %w", err)
	}
	version = nameVersion(version, sum)
	mark, err := versionMark(home, version)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmp, core.VersionFile), mark, 0o644); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	id := sha256.Sum256([]byte(sum + "\x00" + string(mark)))
	dir := filepath.Join(root, version+"-"+hex.EncodeToString(id[:4]))
	now := time.Now()
	if err := os.Chtimes(dir, now, now); err == nil {
		return dir, nil
	}
	if err := os.Rename(tmp, dir); err != nil {
		if _, serr := os.Stat(filepath.Join(dir, core.VersionFile)); serr == nil {
			return dir, nil // another process made the same copy first
		}
		return "", err
	}
	return dir, nil
}

// VersionMark is the content of core.VersionFile for a deployed copy of the files in def.Dir: its
// reader keeps its data elsewhere, so it names no home. digest is a hash of those files.
func VersionMark(ctx context.Context, def core.Definition, digest string) ([]byte, error) {
	version := def.Version
	if version == "" {
		version = nameVersion(WorkingVersion(ctx, def.Dir, nil), digest)
	}
	return versionMark("", version)
}

// nameVersion is version, made unique with the hash of the files where a commit does not name them.
func nameVersion(version, sum string) string {
	switch {
	case version == "":
		return "files-" + sum[:8]
	case strings.HasSuffix(version, "-dirty"):
		return version + "-" + sum[:8]
	}
	return version
}

func versionMark(home, version string) ([]byte, error) {
	return json.Marshal(core.DefinitionOrigin{Home: home, Version: version})
}

// findVersion returns the copy of a committed version that root already has.
func findVersion(root, home, version string) (string, bool) {
	want, err := versionMark(home, version)
	if err != nil {
		return "", false
	}
	dirs, _ := filepath.Glob(filepath.Join(root, version+"-*"))
	for _, dir := range dirs {
		now := time.Now()
		if mark, err := os.ReadFile(filepath.Join(dir, core.VersionFile)); err == nil && string(mark) == string(want) && os.Chtimes(dir, now, now) == nil {
			return dir, true
		}
	}
	return "", false
}

// versionHash is HashPath that also covers what a script or a link depends on beside its content.
func versionHash(dir string) (string, error) {
	sum, err := HashPath(dir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintln(h, sum)
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		if e.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			fmt.Fprintf(h, "%s -> %s\n", strings.TrimPrefix(p, dir), target)
			return err
		}
		info, err := e.Info()
		if err == nil && info.Mode()&0o111 != 0 {
			fmt.Fprintln(h, strings.TrimPrefix(p, dir))
		}
		return err
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

// PruneVersions removes the copies under root that nobody took for a week, except those in keep.
func PruneVersions(root string, keep ...string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		info, err := e.Info()
		if err != nil || slices.Contains(keep, dir) || time.Since(info.ModTime()) < versionKeep {
			continue
		}
		errs = append(errs, os.RemoveAll(dir))
	}
	return errors.Join(errs...)
}

func definitionFiles(ctx context.Context, dir string, exclude []string) ([]string, error) {
	skip := func(rel string) bool {
		return slices.ContainsFunc(exclude, func(p string) bool {
			ex, ok := relativeTo(dir, p)
			return ok && (rel == ex || strings.HasPrefix(rel, ex+string(filepath.Separator)))
		})
	}
	var out []string
	tracked := strings.Split(gitOut(ctx, dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard"), "\x00")
	if slices.Contains(tracked, "factory.yaml") {
		for _, rel := range tracked {
			rel = filepath.FromSlash(rel)
			if info, err := os.Lstat(filepath.Join(dir, rel)); rel == "" || err != nil || info.IsDir() || skip(rel) {
				continue // deleted in the working tree, or a submodule
			}
			out = append(out, rel)
		}
		slices.Sort(out)
		return slices.Compact(out), nil // a file in a merge conflict is listed once per side
	}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		if e.IsDir() {
			if e.Name() == ".git" || e.Name() == "node_modules" || skip(rel) {
				return fs.SkipDir
			}
			return nil
		}
		if !skip(rel) {
			out = append(out, rel)
		}
		return nil
	})
	return out, err
}

// relativeTo returns p relative to dir when it lies inside it.
func relativeTo(dir, p string) (string, bool) {
	rel, err := filepath.Rel(dir, p)
	return rel, err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// copyDefinitionFile copies src/rel with its mode. A link that stays inside src is kept, and one that
// leaves it is replaced by what it points to.
func copyDefinitionFile(src, dst, rel string) error {
	from, to := filepath.Join(src, rel), filepath.Join(dst, rel)
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		target, err := os.Readlink(from)
		if err != nil {
			return err
		}
		if _, inside := relativeTo(src, filepath.Join(filepath.Dir(from), target)); inside && !filepath.IsAbs(target) {
			return os.Symlink(target, to)
		}
		if info, err = os.Stat(from); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // a dangling link
			}
			return err
		}
		if info.IsDir() {
			return copyDefinitionDir(from, to)
		}
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	return copyRegular(from, to, info.Mode().Perm())
}

func copyDefinitionDir(from, to string) error {
	real, err := filepath.EvalSymlinks(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	return filepath.WalkDir(real, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, err := filepath.Rel(real, p)
		if err != nil {
			return err
		}
		return copyDefinitionFile(real, to, rel)
	})
}

func copyRegular(from, to string, mode fs.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeRegular(to, in, mode)
}

func writeRegular(to string, in io.Reader, mode fs.FileMode) error {
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode|0o200)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}
