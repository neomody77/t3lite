package host

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"

	"t3lite.local/server/internal/assets"
	"t3lite.local/server/internal/clientlogs"
	"t3lite.local/server/internal/compat"
	"t3lite.local/server/internal/disabled"
	"t3lite.local/server/internal/peer"
	"t3lite.local/server/internal/plugins"
	"t3lite.local/server/internal/requests"
	"t3lite.local/server/internal/sharing"
	"t3lite.local/server/internal/skills"
	"t3lite.local/server/internal/system"
	"t3lite.local/server/internal/terminal"
	"t3lite.local/server/internal/workbench"
	"t3lite.local/server/internal/workspace"
)

// Inspect only production dispatch points, not tests, permission tables,
// telemetry or RPC error formatting. Never execute arbitrary registered writes
// merely to establish coverage. This is a drift alarm, not a behavioral test.
func routeNames(t *testing.T, path string, names ...string) map[string]bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]bool{}
	add := func(expr ast.Expr) {
		if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			result[s] = true
		}
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || !slices.Contains(names, fn.Name.Name) {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SwitchStmt:
				// The command dispatcher also switches on kind to acquire locks
				// and check thread state. Those checks alone do not route a command.
				if fn.Name.Name == "dispatch" && len(x.Body.List) == 1 {
					return false
				}
			case *ast.CaseClause:
				for _, expr := range x.List {
					add(expr)
				}
			case *ast.BinaryExpr:
				if x.Op == token.EQL || x.Op == token.NEQ {
					lit, literal := x.Y.(*ast.BasicLit)
					if id, ok := x.X.(*ast.Ident); ok && (id.Name == "method" || id.Name == "kind" && x.Op == token.EQL && literal && lit.Value == `"thread.create"`) {
						add(x.Y)
					}
				}
			}
			return true
		})
	}
	return result
}

func TestRPCContractRoutes(t *testing.T) {
	unary := routeNames(t, "server.go", "unary")
	for _, name := range []string{"retained_orchestration.go", "request_answers.go", "../provider/control.go"} {
		for method := range routeNames(t, name, "retainedUnary", "answerUnary", "Dispatch", "missingControlOperation") {
			unary[method] = true
		}
	}
	unary[clientlogs.Method] = true
	stream := routeNames(t, "socket.go", "stream", "streamBatch")
	for _, name := range []string{"retained_orchestration.go", "../provider/control.go"} {
		for method := range routeNames(t, name, "retainedStream", "Subscribe") {
			stream[method] = true
		}
	}
	scopes, schemas := compat.RPCScopes(), compat.RPCPayloadSchemas()
	methods := compat.RPCMethods()
	for method, info := range methods {
		if _, ok := scopes[method]; !ok || len(schemas[method]) == 0 {
			t.Errorf("missing scope or schema: %s", method)
		}
		if slices.Contains(disabled.Methods(), method) || slices.Contains(system.Methods(), method) || slices.Contains(workbench.Methods(), method) || slices.Contains(plugins.Methods(), method) || slices.Contains(skills.Methods(), method) || slices.Contains(peer.Methods, method) {
			continue
		}
		if info.Stream {
			if !stream[method] {
				t.Errorf("unrouted stream: %s", method)
			}
		} else if !unary[method] && !assets.HasMethod(method) && !sharing.HasMethod(method) && !workspace.HasMethod(method) && !terminal.HasMethod(method) && !slices.Contains(requests.Methods(), method) {
			t.Errorf("unrouted unary: %s", method)
		}
	}
	t.Logf("checked %d RPC declarations", len(methods))
}

func TestOrchestrationCommandCoverage(t *testing.T) {
	var schema struct {
		AnyOf []struct {
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
		} `json:"anyOf"`
	}
	if err := json.Unmarshal(compat.RPCPayloadSchemas()["orchestration.dispatchCommand"], &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.AnyOf) == 0 {
		t.Fatal("command schema no longer enumerates alternatives")
	}
	routed := routeNames(t, "../orchestration/engine.go", "dispatch")
	// Explicitly out of scope or internal to the upstream Node implementation.
	// A new wire command must get a handler or a documented scope decision.
	excluded := map[string]string{
		"thread.pull-request.link": "Git", "thread.pull-request.unlink": "Git", "thread.pull-request-link.sync": "Git", "thread.issue.link": "Git", "thread.issue.unlink": "Git", "thread.pull-request.watch": "Git", "thread.pull-request.sync": "Git", "checkpoint.rollback": "checkpoints",
		"thread.title.regeneration.complete": "upstream title service", "notification.delivery.accept": "upstream notification service", "thread.created.record": "upstream import",
	}
	seen := map[string]bool{}
	for _, row := range schema.AnyOf {
		tags := row.Properties["type"].Enum
		if len(tags) != 1 {
			t.Fatal("unexpected command discriminator")
		}
		tag := tags[0]
		seen[tag] = true
		handled := routed[tag] || sharing.HandlesCommand(Object{"type": tag})
		if !handled && excluded[tag] == "" {
			t.Errorf("command has no dispatch path: %s", tag)
		}
		if handled && excluded[tag] != "" {
			t.Errorf("remove stale exclusion for %s", tag)
		}
	}
	for tag := range excluded {
		if !seen[tag] {
			t.Errorf("unknown excluded command %s", tag)
		}
	}
	t.Logf("checked %d commands, %d excluded", len(seen), len(excluded))
}
