package localgit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

type prFile struct {
	Next int         `json:"next"`
	PRs  []*prRecord `json:"prs"`
}

func (v *VCS) prPath(repo string) string { return filepath.Join(v.baseDir, repo+".prs.json") }

func (v *VCS) load(repo string) (*prFile, error) {
	if err := validateRepoName(repo); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(v.prPath(repo))
	if errors.Is(err, os.ErrNotExist) {
		return &prFile{Next: 1}, nil
	}
	if err != nil {
		return nil, err
	}
	var f prFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", v.prPath(repo), err)
	}
	if f.Next < 1 {
		f.Next = len(f.PRs) + 1
	}
	return &f, nil
}

// lockFile keeps other adapters of the same repository, in this process or another one, from writing
// its PR file until unlock is called.
func (v *VCS) lockFile(repo string) (unlock func(), err error) {
	if err := validateRepoName(repo); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(v.baseDir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(v.prPath(repo)+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return func() { _ = f.Close() }, nil // closing the file drops the lock
}

func (v *VCS) save(repo string, f *prFile) error {
	p := v.prPath(repo)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".prs-*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(data, '\n'))
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// find returns the PR for branch: the open one, else the most recent.
func (f *prFile) find(branch string) *prRecord {
	var last *prRecord
	for _, p := range f.PRs {
		if p.Branch != branch {
			continue
		}
		if p.State == "open" {
			return p
		}
		last = p
	}
	return last
}
