package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// kernelForbidden are names that core must not declare: the agent runtime and the run store live in
// plugins/runtimekit, output modes in plugins/vcs, the schedule grammar and webhooks in plugins/triggerkit.
var kernelForbidden = map[string]bool{
	"Executor": true, "Agent": true, "Workspace": true, "WorkspaceSpec": true, "AgentCmd": true,
	"AgentRunSpec": true, "Caps": true, "IsolationRank": true, "RunRecord": true, "RunCompletion": true,
	"SkillSpec": true, "MCPSpec": true, "ToolSpec": true, "RoleSpec": true, "AgentSpec": true,
	"HarnessHuman": true, "ExecutorConfig": true, "LocalMCPBinding": true, "DefaultsConfig": true,
	"OutputMode": true, "OutputReadOnly": true, "OutputCreatePR": true,
	"Schedule": true, "ParseSchedule": true, "ScheduleParserSlot": true, "ScheduleParser": true, "NewSchedule": true,
	"WebhookConfig": true, "ParseWebhookEvent": true, "EventWebhook": true,
}

// TestCoreDeclaresNoRuntimeIdentifiers keeps the agent runtime, the run store and the trigger grammar out of core.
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
			t.Errorf("%s: core declares %s, which belongs in a plugin", fset.Position(id.Pos()), id.Name)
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

// hostingVendor matches the tracker and code-host names that the Air surface must leave to the plugins.
var hostingVendor = regexp.MustCompile(`(?i)youtrack|github|gitlab|jira`)

// TestAirNamesNoHostingVendor keeps tracker and code-host knowledge out of the Air surface: the
// plugin that owns a vendor registers its native trigger mapper through triggerkit.
func TestAirNamesNoHostingVendor(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, "../../plugins/surfaces/air", func(fi fs.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if ok && gen.Tok == token.IMPORT {
					continue
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && hostingVendor.MatchString(lit.Value) {
						t.Errorf("%s: the Air surface names a vendor in %s", fset.Position(lit.Pos()), lit.Value)
					}
					return true
				})
			}
		}
	}
}
