package providers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
)

// Every id a value can be stored under has a name of its own: this
// package's providers, read from their Name methods so a new one cannot
// be left out, the catalog's own, and the source a download came through.
func TestEveryProviderHasADisplayName(t *testing.T) {
	t.Parallel()
	ids := map[string]string{string(model.SourceYouTube): "waxbin", ProviderCoverArtArchive: "coverart.go"}
	for _, id := range enrich.ReservedProviderNames() {
		if id != model.EnrichProviderNone {
			ids[id] = "waxbin"
		}
	}
	if _, ok := ids[model.EnrichProviderMBEdition]; !ok {
		t.Errorf("the catalog no longer reserves %q", model.EnrichProviderMBEdition)
	}
	own := 0
	for typ, id := range ownProviderIDs(t) {
		own++
		ids[id] = typ
	}
	if own == 0 {
		t.Fatal("no Name method was read from this package")
	}
	for id, from := range ids {
		if name := DisplayName(id); name == id || strings.TrimSpace(name) == "" {
			t.Errorf("provider %q (%s) has no display name", id, from)
		}
	}
	if got := DisplayName("regionaldb"); got != "regionaldb" {
		t.Errorf("an unknown id reads %q, want itself", got)
	}
}

// ownProviderIDs is the id each of this package's providers answers from
// Name, by type. A bridge's is its remote's to choose.
func ownProviderIDs(t *testing.T) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name.Name != "Name" || len(fn.Type.Params.List) > 0 {
				continue
			}
			recv := fn.Recv.List[0].Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			typ := recv.(*ast.Ident).Name
			if typ == "HTTPBridge" {
				continue
			}
			var id string
			if ret, ok := fn.Body.List[0].(*ast.ReturnStmt); ok {
				if lit, ok := ret.Results[0].(*ast.BasicLit); ok {
					id, _ = strconv.Unquote(lit.Value)
				}
			}
			if id == "" {
				t.Errorf("%s: Name returns no string literal, so its id cannot be checked here", typ)
				continue
			}
			out[typ] = id
		}
	}
	return out
}
