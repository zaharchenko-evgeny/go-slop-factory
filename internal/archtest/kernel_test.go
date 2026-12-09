package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strings"
	"testing"
)

// kernelForbidden are agent-runtime and run-store names that live in plugins/runtimekit.
var kernelForbidden = map[string]bool{
	"Executor": true, "Agent": true, "Workspace": true, "WorkspaceSpec": true, "AgentCmd": true,
	"AgentRunSpec": true, "Caps": true, "IsolationRank": true, "RunRecord": true, "RunCompletion": true,
	"SkillSpec": true, "MCPSpec": true, "ToolSpec": true, "RoleSpec": true, "AgentSpec": true,
	"HarnessHuman": true, "ExecutorConfig": true, "LocalMCPBinding": true, "DefaultsConfig": true,
}

// TestCoreDeclaresNoRuntimeIdentifiers keeps the agent runtime and the run store out of core.
func TestCoreDeclaresNoRuntimeIdentifiers(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, "../../core", func(fi fs.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	report := func(id *ast.Ident) {
		if kernelForbidden[id.Name] {
			t.Errorf("%s: core declares %s, which belongs in plugins/runtimekit", fset.Position(id.Pos()), id.Name)
		}
	}
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					if d.Recv == nil {
						report(d.Name)
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						switch s := spec.(type) {
						case *ast.TypeSpec:
							report(s.Name)
						case *ast.ValueSpec:
							for _, name := range s.Names {
								report(name)
							}
						}
					}
				}
			}
		}
	}
}
