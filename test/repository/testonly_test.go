package repository

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testSeams are the functions of the code that only tests call, on purpose,
// each with why: what a test of another package sets or reads through it,
// which a _test.go file of the function's own package could not give that
// package. Every other function the code declares is called by the code.
var testSeams = map[string]string{
	"internal/allocapi.Owner":                "the placement of equal members the allocator's tests check theirs against",
	"internal/config.Validate":               "the check of a configuration a test builds in Go rather than writes as a file",
	"internal/config.SetWatchTicked":         "what a test of an exporter in a child process waits for at the watch's tick",
	"internal/config.SetDefinitionEncoded":   "how a test of a reload counts the definitions it encodes",
	"internal/exporter.SetReadHeaderTimeout": "the limit a test on a busy machine gives the request headers",
	"internal/fetch.ForgetSigV4Configs":      "forgets the AWS configurations a test read from the environment it changes",
	"internal/fetch.SetTLSHandshakeTimeout":  "the limit a test on a busy machine gives a TLS handshake",
	"internal/fetch.SetGRPCConnectTimeout":   "the limit a test on a busy machine gives a gRPC connection",
	"internal/fetch.UnbuiltRequestTypes":     "the request types a build leaves out, which the generator of the request key catalogue (make schemas) needs all of",
	"internal/fetch.GoTypeShape":             "the shape the generator of the request key catalogue (make schemas) writes of a key's Go type",
	"internal/fetch/sql.UseSQLTestDriver":    "the stand-in database the tests of other packages reach through the sql request type's own pools",
	"internal/fetch/opcuawire.NewStandIn":    "the stand-in OPC UA server the tests of the opcua type, the exporter and the allocator reach, which speaks the package's own codec and secure channel as a server",
	// Written in two parts, as TestNoTestRunsInParallel looks for the name
	// in the files of this package, none of which may call it.
	"internal/transform.Isolate" + "PythonWorkers": "a pool of Python workers of a test's own, whose counts it reads",
	"internal/transform.ReadableDecoders":          "the decoders a transform reads, which the checks of internal/config are held to",
}

// testSupportPackages are the packages that exist for tests: everything they
// declare is for tests.
var testSupportPackages = []string{"internal/testutil", "internal/fetch/fetchtest", "internal/kafkatest", "internal/ipmitest", "internal/mongotest", "internal/jolokiatest", "internal/gcpmonitoringtest", "internal/bacnettest", "internal/ldaptest", "internal/kubetest", "internal/grpctest", "internal/redistest", "internal/sqltest", "internal/sshtest", "test", "tools", "third_party"}

// No function of the code is called by tests alone, but for the seams the
// tests of other packages need (testSeams): a function a package's own
// tests alone call belongs in one of its _test.go files, and a wrapper the
// code does not go through is a second path for the tests to check instead
// of the code's own. A function counts as called where its name is used in
// a Go file of the code that is not a test, outside its own body: a call,
// or a value of a function or method, or an interface's method of that
// name. Exported methods are left out, since an interface of another
// module (a json.Marshaler, an http.Handler) calls them by their name.
func TestNoFunctionOfTheCodeIsCalledByTestsAlone(t *testing.T) {
	type decl struct {
		dir, name, recv string
		pos             token.Position
		exported        bool
	}
	var decls []decl
	// used and tested are the names the code and the tests use, each as the
	// directory of its package and the name.
	used, tested := map[string]bool{}, map[string]bool{}
	fset := token.NewFileSet()
	modulePath := moduleName(t)
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != "." && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "zz_") || name == "testdata" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		dir := filepath.ToSlash(filepath.Dir(path))
		support := slices.ContainsFunc(testSupportPackages, func(p string) bool { return dir == p || strings.HasPrefix(dir, p+"/") })
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		isTest := strings.HasSuffix(path, "_test.go")
		for _, d := range file.Decls {
			f, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			exportedMethod := f.Recv != nil && f.Name.IsExported()
			if !isTest && !support && f.Name.Name != "init" && f.Name.Name != "main" && !exportedMethod {
				recv := ""
				if f.Recv != nil {
					recv = receiverName(f.Recv.List[0].Type)
				}
				decls = append(decls, decl{dir: dir, name: f.Name.Name, recv: recv, pos: fset.Position(f.Pos()), exported: f.Name.IsExported()})
			}
		}
		// The packages the file imports, by the name it uses for each, as
		// the directory of the module each is, "" for one of another
		// module.
		imported := map[string]string{}
		for _, spec := range file.Imports {
			path := strings.Trim(spec.Path.Value, `"`)
			name := path[strings.LastIndex(path, "/")+1:]
			if spec.Name != nil {
				name = spec.Name.Name
			}
			imported[name] = strings.TrimPrefix(path, modulePath+"/")
			if !strings.HasPrefix(path, modulePath+"/") {
				imported[name] = ""
			}
		}
		note := func(where, name string) {
			if isTest || support {
				tested[where+"."+name] = true
			} else {
				used[where+"."+name] = true
			}
		}
		// Every name the file uses, but a function's use of itself: a name
		// of the file's package, or one of a package it imports.
		var within *ast.FuncDecl
		var visit func(n ast.Node) bool
		visit = func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				within = n
				if n.Recv != nil {
					ast.Inspect(n.Recv, visit)
				}
				ast.Inspect(n.Type, visit)
				if n.Body != nil {
					ast.Inspect(n.Body, visit)
				}
				within = nil
				return false
			case *ast.SelectorExpr:
				if x, ok := n.X.(*ast.Ident); ok {
					if pkg, isPackage := imported[x.Name]; isPackage {
						if pkg != "" {
							note(pkg, n.Sel.Name)
						}
						return false
					}
				}
			case *ast.Ident:
				if within == nil || n.Name != within.Name.Name {
					note(dir, n.Name)
				}
			}
			return true
		}
		ast.Inspect(file, visit)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(decls) < 1000 {
		t.Fatalf("only %d functions were read from the code; the walk has stopped finding them", len(decls))
	}
	declared := map[string]bool{}
	for _, d := range decls {
		declared[d.dir+"."+d.name] = true
	}
	for seam := range testSeams {
		if !declared[seam] {
			t.Errorf("testSeams lists %s, which the code does not declare", seam)
		}
	}
	for _, d := range decls {
		name := d.dir + "." + d.name
		if d.recv != "" {
			name = d.dir + "." + d.recv + "." + d.name
		}
		called := used[d.dir+"."+d.name]
		_, seam := testSeams[d.dir+"."+d.name]
		switch {
		case called && seam:
			t.Errorf("%s is called by the code, so it is no seam for tests: take it out of testSeams", name)
		case called || seam:
		case tested[d.dir+"."+d.name]:
			t.Errorf("%s: %s is called by tests alone: move it to a _test.go file of its package, or have the tests go through the code's own path", d.pos, name)
		default:
			t.Errorf("%s: %s is called by nothing", d.pos, name)
		}
	}
}

// receiverName is the name of a method's receiver type.
func receiverName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return receiverName(e.X)
	case *ast.IndexExpr:
		return receiverName(e.X)
	case *ast.IndexListExpr:
		return receiverName(e.X)
	case *ast.Ident:
		return e.Name
	}
	return ""
}

// moduleName is the module's path, from go.mod.
func moduleName(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	return strings.TrimSpace(strings.TrimPrefix(line, "module"))
}
