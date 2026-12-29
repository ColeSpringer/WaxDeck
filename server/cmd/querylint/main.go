// Command querylint forbids bare item and track queries in the service
// package. A listing never offers an archived item, and
// two dozen call sites build one of these queries, so the predicate
// lives in one helper (service.visibleItems / visibleTracks) rather than
// at each of them. A query built with query.New(query.EntityItems) or
// query.New(query.EntityTracks) has skipped the helper and, unless it is
// an audit or a sweep, is a listing that will answer with deleted items.
// Test files are exempt; files the host's build leaves out are not.
//
// The allowlist below is the exception list: surfaces whose job is to
// see everything the catalog holds. Adding to it is a decision, which is
// why it lives here rather than in a comment at the call site.
//
// Run as: go run ./cmd/querylint ./...
package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/singlechecker"

	"github.com/colespringer/waxdeck/server/cmd/internal/lintsrc"
)

var analyzer = &analysis.Analyzer{
	Name: "querylint",
	Doc:  "forbids bare item/track queries outside the visibleItems helpers",
	Run:  run,
}

func main() { singlechecker.Main(analyzer) }

// guardedPackage is the only package the rule applies to. Every catalog
// listing is assembled here; the adapters call services rather than the
// facade, so they have no query to build.
const guardedPackage = "github.com/colespringer/waxdeck/server/internal/service"

// helperFile is where the two helpers live, and the one file allowed to
// build these queries without a state predicate.
const helperFile = "itemquery.go"

// allowed lists the functions that legitimately see the whole catalog,
// archived items included, by file and enclosing function. These are
// audits, sweeps, dedupe units, coverage counts, and organize plans:
// surfaces about what the catalog holds rather than about what a
// listener is offered.
var allowed = map[string]map[string]bool{
	"editor_handlocks.go": {
		// A rename writes every member the entity has, archived ones too.
		"refuseHeldRename": true,
	},
	"health.go": {
		// The health grade (already narrowed to present items), the
		// lyrics and unofficial-tag sweeps behind it, and the organize
		// plan it previews.
		"SweepHealth":      true,
		"lyricsPresence":   true,
		"unofficialItems":  true,
		"readPlannedMoves": true,
	},
	// A path fix plans the organize moves for the items it names, and a
	// re-check reads its rule's items in the sweep's own scope.
	"healthfix.go": {"fixPaths": true, "presentItems": true},
	// The genre normalizer rewrites tags wherever they are.
	"genres.go": {"runGenreNormalize": true},
	// A song in the trash is still one of its album's, which an approval that
	// joins the album and an undo that empties it both go by.
	"heldjoin.go": {"everyoneOn": true},
	// The enrichment exclusion is a rule document the library applies
	// itself, never a listing.
	"matching.go": {"enrichExclusionDoc": true},
	// Coverage counts answer "of everything in the catalog, how much is
	// enriched"; filtering would flatter the number.
	"enrichment.go": {"progress": true},
	// Organize plans move files on disk, not listings.
	"organize.go": {"organizePlanFor": true},
	// The sync reconciler must see a trashed member as "the owner
	// removed this" - never as "vanished, download it again".
	"core.go": {"itemViewsByPID": true},
	// The admin library row counts what a root holds.
	"rootadmin.go": {"libraryItemCount": true},
	// A scan joins a file naming a recording id to the track holding it,
	// trashed or not, so the guard against that fold sees the trash too.
	"recordingguard.go": {"readRecordingHolders": true},
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != guardedPackage {
		return nil, nil
	}
	files, err := lintsrc.Files(pass, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		name := filepath.Base(pass.Fset.Position(file.Pos()).Filename)
		if name == helperFile {
			continue
		}
		// The whole file, not just its FuncDecls. A package-level var can
		// hold a query as easily as a function body can - reads.go
		// already keeps a map of closures at package scope - and walking
		// only the declarations that happen to be functions is precisely
		// the "nine of them get missed and nothing catches it" hole this
		// exists to close.
		ast.Inspect(file, func(n ast.Node) bool {
			if fn, ok := n.(*ast.FuncDecl); ok {
				if allowed[name][fn.Name.Name] {
					// Skipped whole: an allowed function's body is
					// allowed, closures inside it included.
					return false
				}
				return true
			}
			call, ok := n.(*ast.CallExpr)
			if !ok || !isBareItemQuery(call) {
				return true
			}
			where := enclosing(file, call.Pos())
			pass.Reportf(call.Pos(),
				"bare item/track query in %s: build it with visibleItems or visibleTracks so a trashed item stays out of the listing, or add %s to querylint's allowlist with a reason",
				where, where)
			return true
		})
	}
	return nil, nil
}

// enclosing names the function a position sits in, for the message and
// for the allowlist entry a reader has to write. A query at package
// scope belongs to no function, and says so.
func enclosing(file *ast.File, pos token.Pos) string {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Pos() <= pos && pos <= fn.End() {
			return fn.Name.Name
		}
	}
	return "a package-level declaration"
}

// isBareItemQuery reports a call to query.New with EntityItems or
// EntityTracks. Matched syntactically on the qualified names, which is
// enough: query is the package's only import spelled that way, and a
// renamed import would have to be deliberate.
func isBareItemQuery(call *ast.CallExpr) bool {
	if !isSelector(call.Fun, "query", "New") || len(call.Args) != 1 {
		return false
	}
	return isSelector(call.Args[0], "query", "EntityItems") ||
		isSelector(call.Args[0], "query", "EntityTracks")
}

// isSelector reports whether e is the expression pkg.name.
func isSelector(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	return ok && ident.Name == pkg
}
