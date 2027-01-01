// Package markdown is a tracker storing one task per <dir>/<id>.md file
// (YAML frontmatter + markdown body).
package markdown

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const adapter = "markdown"

type plugin struct{}

// Plugin registers the "markdown" tracker adapter.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "tracker-markdown" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterTracker(adapter, func(name string, pc core.ProviderConfig) (core.Tracker, error) {
		cfg, err := trackerkit.ParseConfig(pc)
		if err != nil {
			return nil, fmt.Errorf("tracker %q config: %w", name, err)
		}
		return New(name, cfg)
	})
	core.RegisterEventProducer(r, adapter, func(def core.Definition, envName string, _ map[string]any) []string {
		if trackerkit.EnvTrackerAdapter(def, envName) == adapter {
			return trackerkit.PollEventKinds()
		}
		return nil
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindTracker, Name: adapter,
		Summary: "Offline tracker, one Markdown file per task", ConfigPath: "factory.yaml: trackers.<name>", Doc: doc})
	return nil
}

//go:embed doc.md
var doc string

// New builds a markdown tracker rooted at cfg.Path.
func New(name string, cfg trackerkit.Config) (core.Tracker, error) {
	if cfg.Path == "" {
		return nil, fmt.Errorf("tracker %q: markdown adapter requires path", name)
	}
	s := &store{dir: cfg.Path}
	if err := s.Init(context.Background()); err != nil {
		return nil, err
	}
	return trackerkit.NewBase(name, cfg, s), nil
}

type store struct{ dir string }

func (s *store) Init(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.MkdirAll(s.dir, 0o755)
}

func (s *store) Lock(ctx context.Context) (func(), error) { return trackerkit.LockDir(ctx, s.dir) }

func (s *store) path(id string) (string, error) {
	if id == "" || id != filepath.Base(id) || strings.HasPrefix(id, ".") {
		return "", fmt.Errorf("invalid task id %q", id)
	}
	return filepath.Join(s.dir, id+".md"), nil
}

func (s *store) URL(id string) string {
	p, _ := s.path(id)
	return p
}

func (s *store) Load(ctx context.Context, id string) (*trackerkit.Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := s.path(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, trackerkit.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t, err := parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	t.ID = id
	return t, nil
}

func (s *store) Save(ctx context.Context, t *trackerkit.Task) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := s.path(t.ID)
	if err != nil {
		return err
	}
	data, err := render(t)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, "."+t.ID+".*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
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

func (s *store) All(ctx context.Context) ([]*trackerkit.Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join(s.dir, "*.md"))
	if err != nil {
		return nil, err
	}
	var out []*trackerkit.Task
	for _, f := range files {
		t, err := s.Load(ctx, strings.TrimSuffix(filepath.Base(f), ".md"))
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

var fence = []byte("---\n")

func parse(data []byte) (*trackerkit.Task, error) {
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	if !bytes.HasPrefix(data, fence) {
		return nil, errors.New("missing YAML frontmatter")
	}
	rest := data[len(fence):]
	var front, body []byte
	if bytes.HasPrefix(rest, fence) { // empty frontmatter
		body = rest[len(fence):]
	} else if i := bytes.Index(rest, []byte("\n---\n")); i >= 0 {
		front, body = rest[:i+1], rest[i+5:]
	} else if bytes.HasSuffix(rest, []byte("\n---")) {
		front = rest[:len(rest)-3]
	} else {
		return nil, errors.New("unterminated YAML frontmatter")
	}
	var t trackerkit.Task
	if err := yaml.Unmarshal(front, &t); err != nil {
		return nil, fmt.Errorf("frontmatter: %w", err)
	}
	t.Body = strings.TrimSuffix(strings.TrimPrefix(string(body), "\n"), "\n")
	return &t, nil
}

func render(t *trackerkit.Task) ([]byte, error) {
	front, err := yaml.Marshal(t)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.Write(fence)
	b.Write(front)
	b.WriteString("---\n\n")
	b.WriteString(t.Body)
	if t.Body != "" && !strings.HasSuffix(t.Body, "\n") {
		b.WriteByte('\n')
	}
	return b.Bytes(), nil
}
