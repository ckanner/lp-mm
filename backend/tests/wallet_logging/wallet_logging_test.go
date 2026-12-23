// Package wallet_logging_test keeps wallet messages out of text output. Their
// generated String method prints passwords, codes and tokens in clear text.
package wallet_logging_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	module  = "github.com/ckanner/lp-mm/backend/"
	secrets = module + "internal/gen/wallet"
)

var sinks = []string{"errors", "fmt", "log", "log/slog"}

type listed struct {
	ImportPath, Dir, Export string
	GoFiles                 []string
}

func list(t *testing.T) []listed {
	t.Helper()
	args := []string{"list", "-tags=integration,pgrestart,connected", "-deps", "-export",
		"-json=ImportPath,Dir,Export,GoFiles", "./...", secrets}
	command := exec.Command("go", append(args, sinks...)...)
	command.Dir = "../.."
	out, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	var packages []listed
	for decoder := json.NewDecoder(bytes.NewReader(out)); ; {
		var row listed
		if err := decoder.Decode(&row); errors.Is(err, io.EOF) {
			return packages
		} else if err != nil {
			t.Fatal(err)
		}
		packages = append(packages, row)
	}
}

// carries reports whether printing a value of this static type can reach a
// wallet message. A value already boxed in an interface is beyond this check.
func carries(kind types.Type, seen map[types.Type]bool) bool {
	if seen[kind] {
		return false
	}
	seen[kind] = true
	switch kind := types.Unalias(kind).(type) {
	case *types.Named:
		pkg := kind.Obj().Pkg()
		if pkg != nil && pkg.Path() == secrets {
			return true
		}
		return carries(kind.Underlying(), seen)
	case *types.Pointer:
		return carries(kind.Elem(), seen)
	case *types.Slice:
		return carries(kind.Elem(), seen)
	case *types.Array:
		return carries(kind.Elem(), seen)
	case *types.Chan:
		return carries(kind.Elem(), seen)
	case *types.Map:
		return carries(kind.Key(), seen) || carries(kind.Elem(), seen)
	case *types.Struct:
		for field := range kind.Fields() {
			if carries(field.Type(), seen) {
				return true
			}
		}
	}
	return false
}

// leaks returns the position of every call that would format a wallet message.
func leaks(fset *token.FileSet, imports types.Importer, path string, files []*ast.File) ([]string, error) {
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{}}
	if _, err := (&types.Config{Importer: imports}).Check(path, fset, files, info); err != nil {
		return nil, err
	}
	holds := func(expr ast.Expr) bool { return carries(info.Types[expr].Type, map[types.Type]bool{}) }
	var found []string
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			var name *ast.Ident
			bad := false
			switch callee := ast.Unparen(call.Fun).(type) {
			case *ast.Ident:
				name = callee
			case *ast.SelectorExpr:
				name = callee.Sel
				bad = name.Name == "String" && info.Selections[callee] != nil && holds(callee.X)
			}
			sink := false
			switch object := info.Uses[name].(type) {
			case *types.Builtin:
				sink = slices.Contains([]string{"panic", "print", "println"}, object.Name())
			case *types.Func:
				sink = object.Pkg() != nil && slices.Contains(sinks, object.Pkg().Path())
			}
			if bad || sink && slices.ContainsFunc(call.Args, holds) {
				found = append(found, fset.Position(call.Pos()).String())
			}
			return true
		})
	}
	return found, nil
}

func exports(fset *token.FileSet, packages []listed) types.Importer {
	files := map[string]string{}
	for _, row := range packages {
		files[row.ImportPath] = row.Export
	}
	return importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(files[path])
	})
}

func TestNoWalletMessageReachesTextOutput(t *testing.T) {
	packages, fset, checked := list(t), token.NewFileSet(), 0
	imports := exports(fset, packages)
	for _, row := range packages {
		if !strings.HasPrefix(row.ImportPath, module) || strings.HasPrefix(row.ImportPath, module+"internal/gen/") ||
			len(row.GoFiles) == 0 {
			continue
		}
		var files []*ast.File
		for _, name := range row.GoFiles {
			file, err := parser.ParseFile(fset, filepath.Join(row.Dir, name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, file)
		}
		found, err := leaks(fset, imports, row.ImportPath, files)
		if err != nil || len(found) != 0 {
			t.Error(row.ImportPath, found, err)
		}
		checked++
	}
	if checked < 10 {
		t.Fatal("source inventory", checked)
	}
}

func TestWalletLeakDetector(t *testing.T) {
	const source = `package sample

import (
	"errors"
	"fmt"
	"log"
	"log/slog"

	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
)

type wrapped struct {
	next *wrapped
	rows map[string][1]chan []*wallet.SignInRequest
}

func use(in *wallet.SignInRequest, box wrapped, logger *slog.Logger, plain *log.Logger) {
	fmt.Println(in)               // leak
	_ = fmt.Errorf("%v", *in)     // leak
	log.Printf("%+v", box)        // leak
	plain.Print(in)               // leak
	slog.Info("in", "value", in)  // leak
	logger.Error("x", slog.Any("in", in)) // leak
	_ = errors.New(in.String())   // leak
	_ = (in.String)()             // leak
	print(in)                     // leak
	panic(in)                     // leak
}

func fine(in *wallet.SignInRequest, err error) {
	fmt.Println(in.GetEmail(), len(in.GetPassword()), err)
	slog.Info("in", "email", in.Email)
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "sample.go", source, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	found, err := leaks(fset, exports(fset, list(t)), "sample", []*ast.File{file})
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, position := range found {
		lines[strings.Split(position, ":")[1]] = true
	}
	for number, line := range strings.Split(source, "\n") {
		if strings.HasSuffix(line, "// leak") != lines[strconv.Itoa(number+1)] {
			t.Error("line", number+1, line)
		}
	}
}
