package usecase_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every start of a workflow gives it a deadline or a timeout, or passes the
// options its caller built; the engine refuses a workflow without one.
func TestWorkflowStarts_HaveADeadline(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	require.NoError(t, err)
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)
		files = append(files, file)
	}

	var starts int
	for _, file := range files {
		{
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) < 4 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Start" {
					return true
				}
				if id, ok := call.Args[1].(*ast.Ident); !ok || !strings.HasPrefix(id.Name, "Workflow") {
					return true
				}
				starts++
				assert.True(t, hasDeadline(call), "%s: the start of %v has no WithDeadline or WithTimeout",
					fset.Position(call.Pos()), call.Args[1])
				return true
			})
		}
	}
	assert.Greater(t, starts, 20, "the check found the starts")
}

func hasDeadline(call *ast.CallExpr) bool {
	if call.Ellipsis.IsValid() {
		return true
	}
	for _, arg := range call.Args[4:] {
		c, ok := arg.(*ast.CallExpr)
		if !ok {
			continue
		}
		if id, ok := c.Fun.(*ast.Ident); ok && (id.Name == "WithDeadline" || id.Name == "WithTimeout") {
			return true
		}
	}
	return false
}
