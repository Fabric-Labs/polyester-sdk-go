package polyester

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
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// publicIDFieldFuncs are the codecs functions that name a public ID field:
// the message is their first argument and the proto field name their second.
var publicIDFieldFuncs = map[string]bool{
	"PublicID": true, "PublicIDs": true, "FormatFieldID": true,
	"ParseFieldID": true, "ParseFieldDecimalID": true, "FieldKind": true,
}

// listedPackage is what `go list -export -json` reports of a package.
type listedPackage struct {
	ImportPath string
	Dir        string
	Export     string
	GoFiles    []string
	Standard   bool
}

// fieldUse is a call that names a public ID field. msg is the message's Go
// type when the call fixes it, or the index of the enclosing function's
// parameter that passes it on; field is the proto field name, or the index
// of the parameter that passes it on.
type fieldUse struct {
	pos      token.Position
	msg      types.Type
	msgParam int
	field    string
	fieldArg int
}

// Every call that names a public ID field names a field its message marks
// with id_kind, the message and the field taken together: a misspelt name, a
// field of another message, or one the contract no longer marks fails here
// rather than panicking at run time. A helper that passes its message or
// field name on is checked at each of its callers.
func TestPublicIDFieldsAreAnnotatedFieldsOfTheirMessage(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("go command not found: %v", err)
	}
	cmd := exec.Command(goBin, "list", "-export", "-deps", "-json", "./...")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, stderr.String())
	}
	exports := map[string]string{}
	var own []listedPackage
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var pkg listedPackage
		if err := dec.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		exports[pkg.ImportPath] = pkg.Export
		if !pkg.Standard && strings.HasPrefix(pkg.ImportPath, modulePath) && !strings.HasPrefix(pkg.ImportPath, modulePath+"/gen/") {
			own = append(own, pkg)
		}
	}

	messages := map[string]protoreflect.MessageDescriptor{}
	protoregistry.GlobalTypes.RangeMessages(func(mt protoreflect.MessageType) bool {
		typ := reflect.TypeOf(mt.Zero().Interface()).Elem()
		messages[typ.PkgPath()+"."+typ.Name()] = mt.Descriptor()
		return true
	})

	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		file, ok := exports[path]
		if !ok || file == "" {
			return nil, errors.New("no export data for " + path)
		}
		return os.Open(file)
	})
	// uses holds the calls of each function that passes a message or field
	// name on, by function; direct holds the calls that fix both.
	uses := map[string][]fieldUse{}
	calls := map[string][]*callSite{}
	for _, pkg := range own {
		var files []*ast.File
		for _, name := range pkg.GoFiles {
			file, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, file)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}}
		if _, err := (&types.Config{Importer: imp}).Check(pkg.ImportPath, fset, files, info); err != nil {
			t.Fatalf("type-check %s: %v", pkg.ImportPath, err)
		}
		for _, file := range files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				enclosing, _ := info.Defs[fn.Name].(*types.Func)
				collectFieldUses(fset, info, enclosing, fn, uses, calls)
			}
		}
	}

	checked := 0
	var check func(key string, use fieldUse, depth int)
	check = func(key string, use fieldUse, depth int) {
		if use.msg == nil && use.msgParam < 0 || use.field == "" && use.fieldArg < 0 {
			t.Errorf("%s: the message or field name is neither fixed at the call nor a parameter passed on", use.pos)
			return
		}
		if use.msg != nil && use.fieldArg < 0 {
			checked++
			name := namedMessage(use.msg)
			md, ok := messages[name]
			if !ok {
				t.Errorf("%s: %s is no generated message", use.pos, use.msg)
				return
			}
			if _, ok := publicid.KindOf(md.Fields().ByName(protoreflect.Name(use.field))); !ok {
				t.Errorf("%s: %s has no public ID field %q (no id_kind option)", use.pos, md.FullName(), use.field)
			}
			return
		}
		if depth > 4 {
			t.Errorf("%s: a message or field name passed on too deep to check", use.pos)
			return
		}
		sites := calls[key]
		if len(sites) == 0 {
			t.Errorf("%s: the message or field name comes from %s, which nothing calls with one", use.pos, key)
		}
		for _, site := range sites {
			next := use
			next.pos = site.pos
			if use.msg == nil {
				next.msg, next.msgParam = site.argType(use.msgParam), site.paramOf(use.msgParam)
			}
			if use.fieldArg >= 0 {
				next.field, next.fieldArg = site.literal(use.fieldArg), site.paramOf(use.fieldArg)
				if next.field == "" && next.fieldArg < 0 {
					t.Errorf("%s: field name is neither a literal nor a parameter", site.pos)
					continue
				}
			}
			if next.msg == nil && next.msgParam < 0 {
				t.Errorf("%s: message is neither a generated message nor a parameter", site.pos)
				continue
			}
			check(site.enclosing, next, depth+1)
		}
	}
	for key, list := range uses {
		for _, use := range list {
			check(key, use, 0)
		}
	}
	if checked < 150 {
		t.Fatalf("checked %d calls; the SDK makes more", checked)
	}
}

// callSite is a call of a function that passes a message or field name on.
type callSite struct {
	pos       token.Position
	enclosing string
	args      []ast.Expr
	info      *types.Info
	params    *types.Tuple
}

func (c *callSite) argType(i int) types.Type {
	if i >= len(c.args) || !isMessagePointer(c.info.TypeOf(c.args[i])) {
		return nil
	}
	return c.info.TypeOf(c.args[i])
}

func (c *callSite) literal(i int) string {
	if i >= len(c.args) {
		return ""
	}
	if lit, ok := c.args[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
		s, _ := strconv.Unquote(lit.Value)
		return s
	}
	return ""
}

// paramOf returns the index of the enclosing function's parameter argument i
// is, or -1.
func (c *callSite) paramOf(i int) int {
	if i >= len(c.args) || c.params == nil {
		return -1
	}
	id, ok := c.args[i].(*ast.Ident)
	if !ok {
		return -1
	}
	obj := c.info.Uses[id]
	for p := 0; p < c.params.Len(); p++ {
		if c.params.At(p) == obj {
			return p
		}
	}
	return -1
}

func funcKey(fn *types.Func) string {
	if fn == nil || fn.Pkg() == nil {
		return ""
	}
	return fn.FullName()
}

func isMessagePointer(t types.Type) bool {
	return namedMessage(t) != ""
}

func namedMessage(t types.Type) string {
	ptr, ok := t.(*types.Pointer)
	if !ok {
		return ""
	}
	named, ok := ptr.Elem().(*types.Named)
	if !ok || named.Obj().Pkg() == nil || !strings.HasPrefix(named.Obj().Pkg().Path(), modulePath+"/gen/") {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

// collectFieldUses records the calls in fn that name a public ID field, and
// every call in fn, keyed by callee, for the helpers that pass one on.
func collectFieldUses(fset *token.FileSet, info *types.Info, enclosing *types.Func, fn *ast.FuncDecl, uses map[string][]fieldUse, calls map[string][]*callSite) {
	if enclosing == nil {
		return
	}
	params := enclosing.Type().(*types.Signature).Params()
	key := funcKey(enclosing)
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		var ident *ast.Ident
		switch f := call.Fun.(type) {
		case *ast.Ident:
			ident = f
		case *ast.SelectorExpr:
			ident = f.Sel
		default:
			return true
		}
		callee, ok := info.Uses[ident].(*types.Func)
		if !ok {
			return true
		}
		site := &callSite{pos: fset.Position(call.Pos()), enclosing: key, args: call.Args, info: info, params: params}
		calleeKey := funcKey(callee)
		calls[calleeKey] = append(calls[calleeKey], site)
		if callee.Pkg() == nil || callee.Pkg().Path() != modulePath+"/codecs" || !publicIDFieldFuncs[callee.Name()] || len(call.Args) < 2 {
			return true
		}
		if enclosing.Pkg().Path() == modulePath+"/codecs" && publicIDFieldFuncs[enclosing.Name()] {
			return true // the functions themselves passing a field on
		}
		use := fieldUse{pos: site.pos, msg: site.argType(0), msgParam: site.paramOf(0), field: site.literal(1), fieldArg: -1}
		if use.field == "" {
			use.fieldArg = site.paramOf(1)
		}
		uses[key] = append(uses[key], use)
		return true
	})
}
