package nosharing

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// safeAnnotation marks a type declaration whose author asserts the documented
// contract "safe for concurrent use by multiple goroutines". On a struct type
// it is a trusted assertion (like the stdlib anchor list, but author-owned).
// On an interface type it is a *checked contract*: invokes through the
// interface are treated as reads, and every conversion of a concrete value
// into the interface must supply a provably concurrent-safe implementation —
// the proof obligation moves to the conversion site, where the concrete type
// is visible.
const safeAnnotation = "//safetylint:concurrentsafe"

// collectAnnotatedSafe scans the package AST for annotated type declarations,
// seeds localConcurrentSafe, and exports the ConcurrentSafe Fact immediately
// so same-package go-site analysis (which runs before the derivation export)
// already sees it.
func (a *analyzer) collectAnnotatedSafe() {
	if a.pass == nil {
		return
	}
	for _, f := range a.pass.Files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			declAnnotated := commentHasSafeAnnotation(gd.Doc)
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Assign.IsValid() { // aliases resolve to the aliased type; annotate that instead
					continue
				}
				if !declAnnotated && !commentHasSafeAnnotation(ts.Doc) && !commentHasSafeAnnotation(ts.Comment) {
					continue
				}
				obj, ok := a.pass.TypesInfo.Defs[ts.Name].(*types.TypeName)
				if !ok || obj == nil {
					continue
				}
				if a.annotatedSafe == nil {
					a.annotatedSafe = map[*types.TypeName]bool{}
				}
				a.annotatedSafe[obj] = true
				if a.localConcurrentSafe == nil {
					a.localConcurrentSafe = map[*types.TypeName]bool{}
				}
				a.localConcurrentSafe[obj] = true
			}
		}
	}
	if factsEnabled() {
		for tn := range a.annotatedSafe {
			a.pass.ExportObjectFact(tn, &ConcurrentSafe{})
			if os.Getenv("SAFETYLINT_DEBUG") != "" {
				fmt.Fprintf(os.Stderr, "nosharing: %s: annotated concurrentsafe %s\n", a.pass.Pkg.Path(), tn.Name())
			}
		}
	}
}

func commentHasSafeAnnotation(cg *ast.CommentGroup) bool {
	if cg == nil {
		return false
	}
	// CommentGroup.Text() strips //-directives; inspect the raw list.
	for _, c := range cg.List {
		if c == nil {
			continue
		}
		text := strings.TrimSpace(c.Text)
		if text == safeAnnotation || strings.HasPrefix(text, safeAnnotation+" ") {
			return true
		}
	}
	return false
}

// checkSafeInterfaceConversions enforces the checked half of the interface
// contract: a value converted (MakeInterface), re-boxed (ChangeInterface), or
// asserted (TypeAssert) into an annotated concurrent-safe interface must be
// provably safe for concurrent use. Stdlib anchor interfaces (context.Context,
// net.Conn, ...) are documented contracts trusted without conversion checks.
func (a *analyzer) checkSafeInterfaceConversions(reported map[string]bool) {
	// Ensure same-package derivation ran so locally-derived impls pass.
	a.deriveConcurrentSafeTypes()
	for _, fn := range a.funcs {
		a.checkFnSafeConversions(fn, reported)
	}
}

func (a *analyzer) checkFnSafeConversions(fn *ssa.Function, reported map[string]bool) {
	if fn == nil {
		return
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			switch in := instr.(type) {
			case *ssa.MakeInterface:
				a.checkSafeConversion(reported, in, in.Type(), in.X, false)
			case *ssa.ChangeInterface:
				a.checkSafeConversion(reported, in, in.Type(), in.X, true)
			case *ssa.TypeAssert:
				a.checkSafeConversion(reported, in, in.AssertedType, in.X, true)
			}
		}
	}
	for _, anon := range fn.AnonFuncs {
		a.checkFnSafeConversions(anon, reported)
	}
}

func (a *analyzer) checkSafeConversion(reported map[string]bool, instr ssa.Instruction, target types.Type, src ssa.Value, srcIsInterface bool) {
	tn := a.annotatedSafeInterface(target)
	if tn == nil {
		return
	}
	// A conversion whose result is never used (var _ Iface = &T{} compile
	// checks) cannot share the value; no proof obligation.
	if v, ok := instr.(ssa.Value); ok {
		if refs := v.Referrers(); refs == nil || len(*refs) == 0 {
			return
		}
	}
	if srcIsInterface {
		// Re-boxing from another concurrent-safe interface carries the proof
		// established at the original conversion.
		if isConcurrentSafeType(a.pass, src.Type()) || a.typeAnnotatedOrLocal(src.Type()) {
			return
		}
	} else if a.safeConcreteForInterface(src) {
		return
	}
	pos := instr.Pos()
	if !pos.IsValid() && src != nil {
		pos = src.Pos()
	}
	if !pos.IsValid() {
		if fn := instr.Parent(); fn != nil {
			pos = fn.Pos()
		}
	}
	a.reportAt(reported, pos,
		"%s is not proven safe for concurrent use but is converted to concurrent-safe interface %s (implementations of an annotated interface must be concurrent-safe)",
		types.TypeString(src.Type(), types.RelativeTo(a.pass.Pkg)),
		tn.Name())
}

// annotatedSafeInterface returns the TypeName when t is a named interface
// carrying an authored concurrent-safe contract (same-package annotation or
// imported ConcurrentSafe Fact). Anchor interfaces are excluded: their
// contracts are trusted without conversion checking.
func (a *analyzer) annotatedSafeInterface(t types.Type) *types.TypeName {
	tn := namedTypeName(t)
	if tn == nil || tn.Pkg() == nil {
		return nil
	}
	if _, ok := tn.Type().Underlying().(*types.Interface); !ok {
		return nil
	}
	if concurrentSafeAnchors[tn.Pkg().Path()][tn.Name()] {
		return nil
	}
	if a.annotatedSafe[tn] {
		return tn
	}
	// Interfaces never receive derived Facts, so an imported ConcurrentSafe
	// Fact on an interface TypeName is always an annotation.
	var fact ConcurrentSafe
	if a.pass != nil && factsEnabled() && a.pass.ImportObjectFact(tn, &fact) {
		return tn
	}
	return nil
}

// safeConcreteForInterface reports a concrete value that satisfies the
// conversion obligation: a provably concurrent-safe type, or a pointer-free
// value (the interface boxes an immutable copy; value-receiver methods
// operate on further copies).
func (a *analyzer) safeConcreteForInterface(src ssa.Value) bool {
	if src == nil {
		return true
	}
	if c, ok := src.(*ssa.Const); ok && c.Value == nil {
		return true // nil pointer boxed by a conversion — no state to race on
	}
	t := src.Type()
	if !mayContainPointers(t) {
		return true
	}
	if isConcurrentSafeType(a.pass, t) {
		return true
	}
	return a.typeAnnotatedOrLocal(t)
}

func (a *analyzer) typeAnnotatedOrLocal(t types.Type) bool {
	tn := namedTypeName(t)
	if tn == nil {
		return false
	}
	return a.annotatedSafe[tn] || a.localConcurrentSafe[tn]
}
