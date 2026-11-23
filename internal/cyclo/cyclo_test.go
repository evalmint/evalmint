// Package cyclo keeps functions small: it fails when any non-test function in cmd/ or
// internal/ has a cyclomatic complexity above Max.
package cyclo

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Max is the highest complexity a non-test function may have.
const Max = 15

// complexity is 1 plus one per if, for, range, non-default case, comm clause, && and ||.
func complexity(fn ast.Node) int {
	n := 1
	ast.Inspect(fn, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt:
			n++
		case *ast.CaseClause:
			if x.List != nil {
				n++
			}
		case *ast.CommClause:
			if x.Comm != nil {
				n++
			}
		case *ast.BinaryExpr:
			if x.Op == token.LAND || x.Op == token.LOR {
				n++
			}
		}
		return true
	})
	return n
}

type fnStat struct {
	name string
	n    int
}

func stats(t *testing.T) []fnStat {
	var out []fnStat
	fset := token.NewFileSet()
	for _, dir := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range f.Decls {
				if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
					out = append(out, fnStat{fset.Position(fd.Pos()).String() + " " + fd.Name.Name, complexity(fd)})
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].n > out[j].n })
	return out
}

func TestComplexity(t *testing.T) {
	fns := stats(t)
	total, over10 := 0, 0
	for _, f := range fns {
		total += f.n
		if f.n > 10 {
			over10++
		}
		if f.n > Max {
			t.Errorf("%s: complexity %d, max %d", f.name, f.n, Max)
		}
	}
	if len(fns) > 0 {
		t.Logf("%d functions, average %.2f, %d over 10", len(fns), float64(total)/float64(len(fns)), over10)
	}
}
