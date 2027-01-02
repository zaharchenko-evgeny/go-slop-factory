package runtimekit

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

const followTimeout = 2 * time.Minute

// FollowDefinition fetches branch from the origin of the checkout that keeps def and returns a copy of
// the definition as that branch has it, under root. exclude is as in SnapshotDefinition. The checkout
// itself stays as it is.
func FollowDefinition(ctx context.Context, def core.Definition, branch, root string, exclude []string) (string, error) {
	home := def.HomeDir()
	ref := "refs/factory/follow/" + branch
	ctx, cancel := context.WithTimeout(ctx, followTimeout)
	defer cancel()
	if _, err := git(ctx, home, "fetch", "--quiet", "--no-tags", "origin", "+refs/heads/"+branch+":"+ref); err != nil {
		return "", fmt.Errorf("fetch %s of the definition: %w", branch, err)
	}
	prefix, err := git(ctx, home, "rev-parse", "--show-prefix")
	if err != nil {
		return "", fmt.Errorf("follow %s: %w", branch, err)
	}
	tree := ref + ":" + prefix
	version, err := git(ctx, home, append([]string{"log", "-1", "--format=%h", "--abbrev=12", ref}, definitionPaths(home, exclude)...)...)
	if err != nil || version == "" {
		return "", fmt.Errorf("branch %s has no definition in %q: %w", branch, prefix, cmpErr(err))
	}
	if dir, ok := findVersion(root, home, version); ok {
		return dir, nil
	}
	return writeVersion(root, home, func(dir string) (string, error) {
		top, err := git(ctx, home, "rev-parse", "--show-toplevel") // archive leaves out what is not under its directory
		if err != nil {
			return "", err
		}
		return version, extractTree(ctx, top, tree, dir)
	})
}

func cmpErr(err error) error {
	if err == nil {
		return fs.ErrNotExist
	}
	return err
}

func extractTree(ctx context.Context, repo, tree, dir string) error {
	cmd := gitCmd(ctx, repo, "archive", "--format=tar", tree)
	var errb strings.Builder
	cmd.Stderr = &errb
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	uerr := untar(out, dir)
	_, _ = io.Copy(io.Discard, out)
	if err := errors.Join(uerr, cmd.Wait()); err != nil {
		return fmt.Errorf("read %s: %w: %s", tree, err, strings.TrimSpace(errb.String()))
	}
	return nil
}

func untar(r io.Reader, dir string) error {
	root, err := os.OpenRoot(dir) // a name or a link in the archive cannot lead out of dir
	if err != nil {
		return err
	}
	defer root.Close()
	for tr := tar.NewReader(r); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.FromSlash(strings.TrimSuffix(h.Name, "/"))
		switch h.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeSymlink:
			err = root.Symlink(h.Linkname, name)
		case tar.TypeReg:
			var f *os.File
			if f, err = root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, h.FileInfo().Mode().Perm()|0o200); err == nil {
				_, err = io.Copy(f, tr)
				err = errors.Join(err, f.Close())
			}
		}
		if err != nil {
			return err
		}
	}
}

func gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	return cmd
}

// git returns the trimmed output of a git command and, unlike gitOut, why it failed.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := gitCmd(ctx, dir, args...)
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}
