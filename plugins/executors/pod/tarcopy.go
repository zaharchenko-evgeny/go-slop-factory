package pod

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const maxTreeDepth = 32

// memFile is a file the executor writes into the pod without it existing on the host.
type memFile struct {
	Path string // absolute path in the pod
	Data []byte
	Mode int64
}

// writeTar streams dirs (contents only, symlinks followed) and files as a tar whose names are
// relative to "/", so `tar -x -C /` in the pod restores the same absolute paths. Parent
// directories are not in the archive: the caller creates them, so extraction never chmods a
// system directory.
func writeTar(w io.Writer, dirs []string, files []memFile) error {
	tw := tar.NewWriter(w)
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if err := addTree(tw, d, strings.TrimPrefix(path.Clean(filepath.ToSlash(d)), "/"), 0); err != nil {
			return fmt.Errorf("tar %s: %w", d, err)
		}
	}
	for _, f := range files {
		h := &tar.Header{Name: strings.TrimPrefix(path.Clean(f.Path), "/"), Mode: f.Mode, Size: int64(len(f.Data)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := tw.Write(f.Data); err != nil {
			return err
		}
	}
	return tw.Close()
}

func addTree(tw *tar.Writer, dir, name string, depth int) error {
	if depth > maxTreeDepth {
		return fmt.Errorf("directory nesting over %d (symlink loop?)", maxTreeDepth)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if depth == 0 && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		info, err := os.Stat(p) // follows symlinks; a dangling link is skipped
		if err != nil {
			continue
		}
		n := name + "/" + e.Name()
		switch {
		case info.IsDir():
			if err := tw.WriteHeader(&tar.Header{Name: n + "/", Mode: int64(info.Mode().Perm()), Typeflag: tar.TypeDir}); err != nil {
				return err
			}
			if err := addTree(tw, p, n, depth+1); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			if err := addFile(tw, p, n, info); err != nil {
				return err
			}
		}
	}
	return nil
}

func addFile(tw *tar.Writer, p, name string, info os.FileInfo) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: int64(info.Mode().Perm()), Size: info.Size(), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, info.Size())
	return err
}

// extractTar unpacks regular files and directories of r under dest. It refuses names that
// leave dest and skips links and devices.
func extractTar(r io.Reader, dest string) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read tar: %w", err)
		}
		name := filepath.Clean(filepath.FromSlash(h.Name))
		if name == "." {
			continue
		}
		if !filepath.IsLocal(name) {
			return fmt.Errorf("tar entry %q escapes the destination", h.Name)
		}
		target := filepath.Join(dest, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := writeEntry(target, tr, os.FileMode(h.Mode).Perm()|0o600); err != nil {
				return err
			}
		}
	}
}

func writeEntry(target string, r io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
