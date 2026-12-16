//go:build none

// Run from the repository root with go run tests/frame8141/audit/main.go.
// This compares Git objects, even after the port has added the missing names.
package main

import (
	"archive/tar"
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
)

const (
	base       = "c40b2cda0287918a5c8731c95efef7f4e0cd8f72"
	head       = "7ef6550909252655cb12c437712302d7884c2861"
	prev       = "9dffe6e976cbbb87a84c5fd395448f0950290def" // v1.17.9
	frames     = "e75934e8178cf0f1d16b3713b59b6b324eb2e728" // parent of the frame series
	delegation = "c160a5910e27a2f6f5dd045a0c35b5d51322db87"
	lean       = "0942d719004cc3a4fcfb821a4f9289ab1221df29"
	module     = "github.com/ethereum/go-ethereum/"
)

func git(args ...string) []byte {
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		log.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return out
}

type site struct {
	file string
	line int
}

type tree struct {
	files map[string]*ast.File
	defs  map[string]site
	pos   *token.FileSet
}

func (t tree) location(id *ast.Ident) site {
	p := t.pos.PositionFor(id.Pos(), false)
	return site{p.Filename, p.Line}
}

func parse(rev string) tree {
	t := tree{make(map[string]*ast.File), make(map[string]site), token.NewFileSet()}
	r := tar.NewReader(bytes.NewReader(git("archive", rev, "--", "*.go", ":!*_test.go")))
	for {
		h, err := r.Next()
		if err == io.EOF {
			return t
		}
		if err != nil {
			log.Fatal(err)
		}
		if !strings.HasSuffix(h.Name, ".go") {
			continue
		}
		f, err := parser.ParseFile(t.pos, h.Name, r, 0)
		if err != nil {
			log.Fatal(err)
		}
		t.files[h.Name] = f
		for name, obj := range f.Scope.Objects {
			p := t.pos.PositionFor(obj.Pos(), false)
			t.defs[path.Dir(h.Name)+"."+name] = site{h.Name, p.Line}
		}
	}
}

// Include only lines still present at the pinned tip, excluding unrelated
// edits to the same files between the delegation and frame series.
func blame(file string) map[int]string {
	owners := make(map[int]string)
	for _, line := range strings.Split(string(git("blame", "--incremental", prev+".."+head, "--", file)), "\n") {
		var sha string
		var old, start, count int
		if n, _ := fmt.Sscan(line, &sha, &old, &start, &count); n == 4 && len(sha) == 40 {
			for i := range count {
				owners[start+i] = sha
			}
		}
	}
	return owners
}

func containsPort(owners map[int]string, selected map[string]bool) bool {
	for _, sha := range owners {
		if selected[sha] {
			return true
		}
	}
	return false
}

func main() {
	log.SetFlags(0)
	selected := map[string]bool{delegation: true, lean: true}
	for _, sha := range strings.Fields(string(git("rev-list", frames+".."+head))) {
		selected[sha] = true
	}
	bsc, geth := parse(base), parse(head)
	owners := make(map[string]map[int]string)
	var files int
	uses := make(map[string]site)
	paths := git("diff", "--name-only", delegation+"^", head, "--", "*.go", ":!*_test.go", ":!tests/*")
	for _, file := range strings.Fields(string(paths)) {
		owners[file] = blame(file)
		if !containsPort(owners[file], selected) {
			continue
		}
		files++
		f := geth.files[file]
		imports := make(map[string]string)
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				log.Fatal(err)
			}
			if pkg, ok := strings.CutPrefix(p, module); ok {
				name := path.Base(pkg)
				if imp.Name != nil {
					name = imp.Name.Name
				}
				imports[name] = pkg
			}
		}
		record := func(pkg string, id *ast.Ident) {
			name := pkg + "." + id.Name
			at := geth.location(id)
			if selected[owners[file][at.line]] && geth.defs[name].file != "" && bsc.defs[name].file == "" && uses[name].file == "" {
				uses[name] = at
			}
		}
		for _, id := range f.Unresolved {
			record(path.Dir(file), id)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.Ident:
				if v.Obj != nil && v.Obj.Pos() != v.Pos() && v.Obj == f.Scope.Lookup(v.Name) {
					record(path.Dir(file), v)
				}
			case *ast.SelectorExpr:
				if id, ok := v.X.(*ast.Ident); ok && id.Obj == nil && imports[id.Name] != "" {
					record(imports[id.Name], v.Sel)
				}
			}
			return true
		})
	}
	if files == 0 || len(uses) == 0 {
		log.Fatal("empty audit")
	}
	fmt.Fprintln(os.Stderr, files, "production files,", len(uses), "missing package symbols")
	fmt.Println("scope\tsymbol\tdeclaration commit\tdeclaration\tuse")
	for _, name := range slices.Sorted(maps.Keys(uses)) {
		def, use := geth.defs[name], uses[name]
		if owners[def.file] == nil {
			owners[def.file] = blame(def.file)
		}
		sha := owners[def.file][def.line]
		if sha == "" {
			log.Fatal("no blame for ", name)
		}
		group := "port"
		if !selected[sha] {
			group = "outside"
		}
		fmt.Printf("%s\t%s\t%.9s\t%s:%d\t%s:%d\n", group, name, sha, def.file, def.line, use.file, use.line)
	}
}
