package keepersnap

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Keeper consumes the probe result; it must never probe by itself. This guard
// fails if the package starts importing a network/probe surface or calling a
// channel-health probe entrypoint. (Transitive deps are not inspected here;
// the real-start acceptance also traces the keeper process for INET connects.)
func TestKeeperHasNoProbeOrInetImports(t *testing.T) {
	const module = "github.com/stickland1101/bridge"
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	forbiddenCalls := map[string]bool{"ProbeAll": true, "RunProbeTick": true, "RunProbeTicker": true}
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if path == "net" || strings.HasPrefix(path, "net/") {
				t.Errorf("%s imports network package %q; keeper must stay passive", name, path)
			}
			if path == module+"/internal/channelhealth" {
				t.Errorf("%s imports channelhealth; keeper only reads persisted rows", name)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var callee string
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				callee = fn.Name
			case *ast.SelectorExpr:
				callee = fn.Sel.Name
			}
			if forbiddenCalls[callee] {
				t.Errorf("%s calls probe entrypoint %s; keeper must not probe", name, callee)
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no non-test keeper sources checked")
	}
}
