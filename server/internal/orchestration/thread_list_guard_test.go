package orchestration

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Guard #1: prevent new full-thread table scans via tx.List("thread") or tx.ListMap("thread").
// Metadata scans should use tx.ListThreadHeaders() and only call tx.Get("thread", id) on matches.
func TestNoNewFullThreadListScans(t *testing.T) {
	allowlist := map[string]int{
		"orchestration/native.go": 2,
		"store/failure_compat.go": 1,
	}
	internalRoot := filepath.Join("..")
	fset := token.NewFileSet()
	found := map[string]int{}
	err := filepath.WalkDir(internalRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return parseErr
		}
		rel, relErr := filepath.Rel(internalRoot, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "List" && sel.Sel.Name != "ListMap") {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			arg, err := strconv.Unquote(lit.Value)
			if err != nil || arg != "thread" {
				return true
			}
			found[rel]++
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for rel, count := range found {
		maxAllowed, ok := allowlist[rel]
		if !ok {
			t.Errorf("disallowed full thread scan in %s (%d call(s)): use tx.ListThreadHeaders() instead of tx.List(\"thread\") / tx.ListMap(\"thread\")", rel, count)
			continue
		}
		if count > maxAllowed {
			t.Errorf("new full thread scan added in %s: got %d, allowlisted max %d", rel, count, maxAllowed)
		}
	}
}
