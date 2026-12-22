package main

// Guards for the dash in-process collect-dash wiring. The relay_agents and
// ModelScopeAILeasePath omissions both came from a hand-built composite
// literal; these tests make the flag -> Options mapping explicit and fail on
// the next silently-unwired field.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"testing"
)

func TestDashCollectOptionsWiring(t *testing.T) {
	base := dashCollectWiring{
		DBPath:            "/tmp/bridge.db",
		Socket:            "/tmp/bridge.sock",
		BackendsPath:      "/tmp/backends.json",
		LeasesPath:        "/tmp/leases.json",
		ColabLeasePath:    "/tmp/colab-lease.json",
		KaggleLeasePath:   "/tmp/kaggle-lease.json",
		ModelScopeCNLease: "/tmp/modelscope-cn-lease.json",
		ModelScopeLease:   "/tmp/modelscope-lease.json",
		ModelScopeAILease: "/tmp/modelscope-ai-lease.json",
		SessionsPath:      "/tmp/sessions.jsonl",
		RelayStatusPath:   "/tmp/relay-status.json",
		BranchRepo:        "/tmp/branch-repo",
	}
	// String options deliberately not sourced from dash flags here. Anything
	// else that appears in dashcollect.Options must be wired or fail below.
	unwired := map[string]string{
		"Role":      "dashcollect.normalizeOptions supplies the default",
		"InboxRoot": "supply alerts use the process default",
	}
	legacyOnly := base
	legacyOnly.ModelScopeCNLease = ""
	cases := []struct {
		name   string
		in     dashCollectWiring
		wantCN string
	}{
		{"explicit CN wins", base, base.ModelScopeCNLease},
		{"legacy modelscope fills CN", legacyOnly, base.ModelScopeLease},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := dashCollectOptions(tc.in)
			want := map[string]string{
				"DBPath":                tc.in.DBPath,
				"Socket":                tc.in.Socket,
				"BackendsPath":          tc.in.BackendsPath,
				"LeasesPath":            tc.in.LeasesPath,
				"ColabLeasePath":        tc.in.ColabLeasePath,
				"KaggleLeasePath":       tc.in.KaggleLeasePath,
				"ModelScopeLeasePath":   tc.wantCN,
				"ModelScopeAILeasePath": tc.in.ModelScopeAILease,
				"SessionsPath":          tc.in.SessionsPath,
				"RelayStatusPath":       tc.in.RelayStatusPath,
				"BranchRepo":            tc.in.BranchRepo,
			}
			v := reflect.ValueOf(got)
			typ := v.Type()
			for i := 0; i < typ.NumField(); i++ {
				f := typ.Field(i)
				if f.Type.Kind() != reflect.String {
					continue
				}
				if wantVal, ok := want[f.Name]; ok {
					if gotVal := v.Field(i).String(); gotVal != wantVal {
						t.Errorf("dashcollect.Options.%s=%q, want %q", f.Name, gotVal, wantVal)
					}
					continue
				}
				if _, ok := unwired[f.Name]; ok {
					continue
				}
				t.Errorf("dashcollect.Options.%s is not wired from dash flags; wire it in dashCollectOptions or document the exception", f.Name)
			}
		})
	}
}

// TestDashCollectWiringCallSiteIsComplete keeps the wiring struct literal at
// the cmdDash call site from dropping a field (the original bug shape).
func TestDashCollectWiringCallSiteIsComplete(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "dash.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		id, ok := call.Fun.(*ast.Ident)
		if !ok || id.Name != "dashCollectOptions" || len(call.Args) != 1 {
			return true
		}
		lit, ok := call.Args[0].(*ast.CompositeLit)
		if !ok {
			t.Fatalf("dashCollectOptions argument is %T, want composite literal", call.Args[0])
		}
		set := map[string]bool{}
		for _, elt := range lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if key, ok := kv.Key.(*ast.Ident); ok {
				set[key.Name] = true
			}
		}
		typ := reflect.TypeOf(dashCollectWiring{})
		for i := 0; i < typ.NumField(); i++ {
			if name := typ.Field(i).Name; !set[name] {
				t.Errorf("dashCollectOptions call site does not set %s", name)
			}
		}
		found = true
		return false
	})
	if !found {
		t.Fatal("dashCollectOptions call site not found in dash.go")
	}
}
