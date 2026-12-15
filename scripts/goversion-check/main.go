/* goversion-check: no standard library symbol newer than go.mod's go line
 * (1.128.2). The tree says `go 1.22`; 1.128.1 used os.OpenRoot (Go 1.24),
 * which built here on 1.24 and not on the operator's Go. `go vet`'s
 * stdversion analyzer did not see it: its table of symbols is older than
 * the toolchain. This reads the toolchain's own api/go1.N.txt instead,
 * type-checks every package (tests included) and names each use of a
 * symbol added after go.mod's version.
 *
 * Run with `go run ./scripts/goversion-check` (no binary is left). */
package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

func main() {
	minor, err := modMinor("go.mod")
	if err != nil {
		fail(err)
	}
	added, err := apiAfter(filepath.Join(runtime.GOROOT(), "api"), minor)
	if err != nil {
		fail(err)
	}
	if len(added) == 0 && toolMinor() > minor {
		fail(fmt.Errorf("no api/go1.N.txt read from %s: the check would see nothing", runtime.GOROOT()))
	}
	pkgs, err := listPackages()
	if err != nil {
		fail(err)
	}
	var found []string
	for _, p := range pkgs {
		found = append(found, check(p, append(append(p.Go, p.Cgo...), p.Test...), added)...)
		if len(p.XTest) > 0 {
			found = append(found, check(p, p.XTest, added)...)
		}
	}
	sort.Strings(found)
	if len(found) > 0 {
		fmt.Printf("  FAIL standard library newer than go.mod's go 1.%d:\n", minor)
		for _, f := range found {
			fmt.Println("         " + f)
		}
		os.Exit(1)
	}
	fmt.Printf("  ok   no standard library newer than go.mod's go 1.%d (%d packages, %d symbols known as newer)\n",
		minor, len(pkgs), len(added))
}

func fail(err error) {
	fmt.Println("  FAIL goversion-check:", err)
	os.Exit(1)
}

var goLineRE = regexp.MustCompile(`(?m)^go 1\.(\d+)(\.\d+)?\s*$`)

func modMinor(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	m := goLineRE.FindSubmatch(b)
	if m == nil {
		return 0, fmt.Errorf("no go line in %s", path)
	}
	return strconv.Atoi(string(m[1]))
}

func toolMinor() int {
	v := strings.TrimPrefix(runtime.Version(), "go1.")
	n, _ := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	return n
}

var (
	apiFileRE = regexp.MustCompile(`^go1\.(\d+)\.txt$`)
	pkgRE     = regexp.MustCompile(`^pkg ([^ ,]+)(?: \([^)]*\))?, (.*)$`)
	genericRE = regexp.MustCompile(`\[[^\]]*\]`)
)

/* apiAfter reads api/go1.N.txt for every N > minor: a key per symbol --
 * "os.OpenRoot", "os.Root.Close", "net/http.Server.HTTP2" -- and the
 * version that added it. */
func apiAfter(dir string, minor int) (map[string]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	added := map[string]string{}
	for _, e := range ents {
		m := apiFileRE.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if n <= minor {
			continue
		}
		ver := "go1." + m[1]
		f, err := os.Open(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if k := apiKey(sc.Text()); k != "" {
				if _, ok := added[k]; !ok {
					added[k] = ver
				}
			}
		}
		f.Close()
	}
	return added, nil
}

func apiKey(line string) string {
	if strings.Contains(line, "//deprecated") {
		return "" // marked deprecated in that version, not added
	}
	m := pkgRE.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	pkg, rest := m[1], m[2]
	word := func(s string) string { // up to the first space or (
		if i := strings.IndexAny(s, " ("); i >= 0 {
			return s[:i]
		}
		return s
	}
	switch {
	case strings.HasPrefix(rest, "func "), strings.HasPrefix(rest, "const "), strings.HasPrefix(rest, "var "):
		_, after, _ := strings.Cut(rest, " ")
		return pkg + "." + word(genericRE.ReplaceAllString(after, ""))
	case strings.HasPrefix(rest, "method ("):
		recv, after, ok := strings.Cut(strings.TrimPrefix(rest, "method ("), ") ")
		if !ok {
			return ""
		}
		recv = strings.TrimPrefix(genericRE.ReplaceAllString(recv, ""), "*")
		return pkg + "." + recv + "." + word(after)
	case strings.HasPrefix(rest, "type "):
		after := genericRE.ReplaceAllString(strings.TrimPrefix(rest, "type "), "")
		typ, member, hasMember := strings.Cut(after, ", ")
		name := word(typ)
		if !hasMember {
			return pkg + "." + name
		}
		if strings.HasPrefix(member, "embedded ") {
			return ""
		}
		return pkg + "." + name + "." + word(member)
	}
	return ""
}

type pkg struct {
	ImportPath, Dir      string
	Go, Cgo, Test, XTest []string
}

func listPackages() ([]pkg, error) {
	out, err := exec.Command("go", "list", "-f",
		`{{.ImportPath}}|{{.Dir}}|{{join .GoFiles ","}}|{{join .CgoFiles ","}}|{{join .TestGoFiles ","}}|{{join .XTestGoFiles ","}}`,
		"./...").Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %v", err)
	}
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(s, ",")
	}
	var ps []pkg
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(l, "|")
		if len(f) != 6 {
			continue
		}
		ps = append(ps, pkg{f[0], f[1], split(f[2]), split(f[3]), split(f[4]), split(f[5])})
	}
	return ps, nil
}

func isStd(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".") && path != "C"
}

/* check type-checks one set of files and names each use of a newer
 * symbol. Type errors are not this check's business (go build and go vet
 * say those); what resolved is looked at. */
func check(p pkg, files []string, added map[string]string) []string {
	fset := token.NewFileSet()
	var asts []*ast.File
	for _, name := range files {
		f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		asts = append(asts, f)
	}
	if len(asts) == 0 {
		return nil
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	conf := types.Config{Importer: importer.ForCompiler(fset, "gc", nil), FakeImportC: true, Error: func(error) {}}
	conf.Check(p.ImportPath, fset, asts, info)

	var found []string
	seen := map[string]bool{}
	note := func(pos token.Pos, key string) {
		ver, ok := added[key]
		if !ok {
			return
		}
		at := fset.Position(pos)
		rel, err := filepath.Rel(mustWd(), at.Filename)
		if err != nil {
			rel = at.Filename
		}
		s := fmt.Sprintf("%s:%d: %s is %s", rel, at.Line, key, ver)
		if !seen[s] {
			seen[s] = true
			found = append(found, s)
		}
	}
	// Package-level names: functions, types, constants, variables.
	for id, obj := range info.Uses {
		if obj.Pkg() == nil || !isStd(obj.Pkg().Path()) {
			continue
		}
		if obj.Parent() == obj.Pkg().Scope() {
			note(id.Pos(), obj.Pkg().Path()+"."+obj.Name())
		}
	}
	// Methods and fields, by the type that declares them.
	for sel, s := range info.Selections {
		obj := s.Obj()
		if obj.Pkg() == nil || !isStd(obj.Pkg().Path()) {
			continue
		}
		// The api files list a promoted method under the type it is
		// used on (testing.T.Context, declared on testing.common), so
		// both names are looked up.
		if owner := declaringType(s); owner != "" {
			note(sel.Sel.Pos(), obj.Pkg().Path()+"."+owner+"."+obj.Name())
		}
		if on := namedOf(s.Recv()); on != "" {
			note(sel.Sel.Pos(), obj.Pkg().Path()+"."+on+"."+obj.Name())
		}
	}
	return found
}

// declaringType is the name of the type the selected method or field is
// declared on, after any embedding.
func declaringType(s *types.Selection) string {
	if f, ok := s.Obj().(*types.Func); ok {
		sig, _ := f.Type().(*types.Signature)
		if sig != nil && sig.Recv() != nil {
			return namedOf(sig.Recv().Type())
		}
		return ""
	}
	// A field: walk the index path to the struct that holds it.
	t := s.Recv()
	idx := s.Index()
	owner := namedOf(t)
	for i, n := range idx {
		st, ok := deref(t).Underlying().(*types.Struct)
		if !ok {
			return ""
		}
		owner = namedOf(t)
		if i == len(idx)-1 {
			break
		}
		t = st.Field(n).Type()
	}
	return owner
}

func deref(t types.Type) types.Type {
	if p, ok := t.(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

func namedOf(t types.Type) string {
	t = deref(t)
	switch n := t.(type) {
	case *types.Named:
		return n.Obj().Name()
	case *types.Alias:
		return n.Obj().Name()
	case *types.Interface:
		return ""
	}
	return ""
}

var wd string

func mustWd() string {
	if wd == "" {
		wd, _ = os.Getwd()
	}
	return wd
}
