// Package archtest fails the build when a package import breaks a layering rule from AGENTS.md.
package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/zaharchenko-evgeny/go-slop-factory"

// kits are the shared plugin packages that adapters and surfaces may import.
var kits = []string{
	"plugins/trackerkit", "plugins/vcs", "plugins/notifications", "plugins/logs", "plugins/redact",
	"plugins/executors/common",
}

// coreDeps are the only third-party modules core may import.
var coreDeps = []string{"cel.dev/cel-go", "gopkg.in/yaml.v3"}

// imports maps each package directory (relative to the module root) to its non-test imports.
func imports(t *testing.T) map[string][]string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		pkg, _ := filepath.Rel(root, filepath.Dir(path))
		pkg = filepath.ToSlash(pkg)
		for _, imp := range f.Imports {
			out[pkg] = append(out[pkg], strings.Trim(imp.Path.Value, `"`))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func under(pkg, dir string) bool { return pkg == dir || strings.HasPrefix(pkg, dir+"/") }

func isKit(pkg string) bool {
	return slices.ContainsFunc(kits, func(k string) bool { return under(pkg, k) })
}

// isAdapter reports whether pkg is a concrete plugin: under plugins/, not a kit, not the bundle.
func isAdapter(pkg string) bool {
	return strings.HasPrefix(pkg, "plugins/") && !isKit(pkg)
}

// adapterRoot is the top-level plugin directory that owns pkg, so sibling subpackages may import each other.
func adapterRoot(pkg string) string {
	parts := strings.Split(pkg, "/")
	if len(parts) < 2 {
		return pkg
	}
	return parts[0] + "/" + parts[1]
}

func TestImportBoundaries(t *testing.T) {
	for pkg, imps := range imports(t) {
		for _, imp := range imps {
			local, inModule := strings.CutPrefix(imp, module+"/")
			switch {
			case pkg == "core" && inModule:
				t.Errorf("core imports %s: core must not import any other package of this module", local)
			case pkg == "core" && strings.Contains(imp, ".") &&
				!slices.ContainsFunc(coreDeps, func(d string) bool { return strings.HasPrefix(imp, d) }):
				t.Errorf("core imports %s: core's third-party imports are limited to %v", imp, coreDeps)
			case !inModule:
			case isKit(pkg) && isAdapter(local):
				t.Errorf("%s imports %s: a kit must not import a concrete plugin", pkg, local)
			case isAdapter(pkg) && isAdapter(local) && adapterRoot(pkg) != adapterRoot(local):
				t.Errorf("%s imports %s: a plugin must not import another concrete plugin", pkg, local)
			case under(pkg, "internal") && isAdapter(local):
				t.Errorf("%s imports %s: internal packages reach plugins only through core, a kit, or the plugins bundle", pkg, local)
			case (under(pkg, "plugins") || under(pkg, "core")) && (under(local, "internal/cli") || under(local, "internal/ui") || under(local, "cmd")):
				t.Errorf("%s imports %s: plugins and core must not import the CLI or UI", pkg, local)
			}
		}
	}
}
