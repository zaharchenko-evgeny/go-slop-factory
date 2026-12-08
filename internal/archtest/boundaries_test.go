// Package archtest fails the build when a package import breaks a layering rule from AGENTS.md.
package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/zaharchenko-evgeny/go-slop-factory"

// kits are the shared plugin packages that adapters and surfaces may import.
var kits = []string{
	"plugins/trackerkit", "plugins/vcs", "plugins/notifications", "plugins/logs", "plugins/redact",
	"plugins/executors/common", "plugins/evalkit", "plugins/observerkit",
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

// sameAdapter reports whether a and b are one concrete plugin: the same package, or a package and its subpackage.
func sameAdapter(a, b string) bool { return under(a, b) || under(b, a) }

// isHost reports whether pkg assembles the application: it may import the plugins bundle but no concrete plugin.
func isHost(pkg string) bool {
	return under(pkg, "internal") || under(pkg, "factorycmd") || under(pkg, "cmd")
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
			case isAdapter(pkg) && isAdapter(local) && !sameAdapter(pkg, local):
				t.Errorf("%s imports %s: a plugin must not import another concrete plugin", pkg, local)
			case isHost(pkg) && isAdapter(local):
				t.Errorf("%s imports %s: hosts reach plugins only through core, a kit, or the plugins bundle", pkg, local)
			case (under(pkg, "plugins") || under(pkg, "core")) && (under(local, "internal/cli") || under(local, "internal/ui") || under(local, "cmd")):
				t.Errorf("%s imports %s: plugins and core must not import the CLI or UI", pkg, local)
			}
		}
	}
}

// vendorName matches the name of a concrete tool or platform that only a plugin may know.
var vendorName = regexp.MustCompile(`(?i)docker|github|youtrack|slack|claude|codex|junie|sqlite|\bair\b`)

// coreVendorDebt lists the vendor names still in core code. Remove an entry when you remove the name. Do not add one.
var coreVendorDebt = map[string]bool{}

// TestCoreNamesNoVendor scans identifiers and string literals of core. Comments and the embedded guides are not code.
func TestCoreNamesNoVendor(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, "../../core", func(fi fs.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go") && fi.Name() != "core_docs.go"
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, pkg := range pkgs {
		for path, file := range pkg.Files {
			ast.Inspect(file, func(n ast.Node) bool {
				var text string
				switch v := n.(type) {
				case *ast.Ident:
					text = v.Name
				case *ast.BasicLit:
					if v.Kind == token.STRING {
						text = v.Value
					}
				}
				for _, m := range vendorName.FindAllString(text, -1) {
					key := filepath.Base(path) + ": " + strings.ToLower(m)
					seen[key] = true
					if !coreVendorDebt[key] {
						t.Errorf("%s: core names %q in %s", fset.Position(n.Pos()), m, text)
					}
				}
				return true
			})
		}
	}
	for key := range coreVendorDebt {
		if !seen[key] {
			t.Errorf("coreVendorDebt entry %q is paid: delete it", key)
		}
	}
}

// TestNoInitFunctions keeps registration explicit: a plugin registers in its Register method.
func TestNoInitFunctions(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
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
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "init" {
				t.Errorf("%s: init function", fset.Position(fn.Pos()))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// mutableStateException is the one package-level sync value AGENTS.md allows: the daemon loop registry.
const mutableStateException = "plugins/surfaces/local/local.go: active"

// TestNoPackageMutableState enforces Go rule 4: no package-level sync.Mutex, sync.RWMutex or sync.Map.
func TestNoPackageMutableState(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	seen := false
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
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				if !usesSyncState(vs) {
					continue
				}
				for _, name := range vs.Names {
					if filepath.ToSlash(rel)+": "+name.Name == mutableStateException {
						seen = true
						continue
					}
					t.Errorf("%s: package-level var %s holds sync state", fset.Position(name.Pos()), name.Name)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Errorf("exception %q no longer exists: delete it here and in AGENTS.md", mutableStateException)
	}
}

// usesSyncState reports whether a var's type or initializer names sync.Mutex, sync.RWMutex or sync.Map,
// ignoring function literals, whose locals are not package state.
func usesSyncState(vs *ast.ValueSpec) bool {
	found := false
	check := func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "sync" &&
				(sel.Sel.Name == "Mutex" || sel.Sel.Name == "RWMutex" || sel.Sel.Name == "Map") {
				found = true
			}
		}
		return !found
	}
	if vs.Type != nil {
		ast.Inspect(vs.Type, check)
	}
	for _, v := range vs.Values {
		ast.Inspect(v, check)
	}
	return found
}
