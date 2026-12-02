package client

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// Setting up split DNS starts other programs: PowerShell twice on Windows,
// which took 98 s in a VM, resolvectl on Linux. Run in line, it held back
// the network-change watcher, the path loop, the mesh listener and the local
// API until it was done (found 2026-11-27 in the Windows VM). The tests run in
// userspace mode, where there is no DNS setup, so only the source shows it:
// every call of configureSplitDNS must be a go statement.
func TestSplitDNSSetupRunsBesideStartup(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var inGo, all int
	var inline []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		goCalls := map[*ast.CallExpr]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			if g, ok := n.(*ast.GoStmt); ok {
				goCalls[g.Call] = true
			}
			return true
		})
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "configureSplitDNS" {
				all++
				if goCalls[call] {
					inGo++
				} else {
					inline = append(inline, fset.Position(call.Pos()).String())
				}
			}
			return true
		})
	}
	for _, at := range inline {
		t.Errorf("%s: configureSplitDNS is called in line: on Windows it starts PowerShell, and the watcher, the path loop and the mesh listener wait for it; call it with go", at)
	}
	// The start of a network and the reload after a renewal both set it up.
	if all < 2 {
		t.Errorf("found %d call(s) of configureSplitDNS, want at least 2 (start and reload): renamed? then rename it here too", all)
	}
}
