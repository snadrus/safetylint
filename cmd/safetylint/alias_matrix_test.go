package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var matrixDir = flag.String("matrix-dir", "", "write generated alias programs to a new directory")

// Each path produces an lvalue referring to x. Reuse the declaration when
// both sides use the same path. Each race case has at least one write.
// The final join does not order the two accesses.
var accessPaths = map[string]struct{ setup, expr string }{
	"direct": {"", "x"},
	"ptr":    {"p := &x", "*p"},
	"array":  {"a := [1]*T{&x}", "*a[0]"},
	"slice":  {"s := []*T{&x}", "*s[0]"},
	"map":    {`m := map[string]*T{"k": &x}`, `*m["k"]`},
	"iface":  {"var v any = &x", "*v.(*T)"},
	"field":  {"b := Box{p: &x}", "*b.p"},
	"atomic": {"var z atomic.Pointer[T]; z.Store(&x)", "*z.Load()"},
	"fn":     {"f := func() *T { return &x }", "*f()"},
	"method": {"c := Box{p: &x}", "*c.get()"},
	"helper": {"h := &x", "*id(h)"},
	"copy":   {"q := Box{p: &x}; r := q", "*r.p"},
}

func aliasProgram(left, right, ops, kind string, siblings, disjoint bool) string {
	var b strings.Builder
	fmt.Fprintln(&b, "package main")
	if left == "atomic" || right == "atomic" {
		fmt.Fprintln(&b, `import "sync/atomic"`)
	}
	if kind == "array" {
		fmt.Fprintln(&b, "type T [1]int")
	} else if kind != "int" {
		fmt.Fprintln(&b, "type T struct{ n int }")
		if kind == "call" {
			fmt.Fprintln(&b, "func read(p *T){ println(p.n) }")
			fmt.Fprintln(&b, "func write(p *T){ p.n++ }")
		}
	} else {
		fmt.Fprintln(&b, "type T = int")
	}
	fmt.Fprintln(&b, `type Box struct{ p *T }
func (c Box) get() *T { return c.p }
func id(p *T) *T { return p }
func main() {
 var x T`)
	lhs, rhs := accessPaths[left], accessPaths[right]
	if disjoint {
		fmt.Fprintln(&b, "var y T")
		rhs.setup = strings.ReplaceAll(rhs.setup, "&x", "&y")
		if right == "direct" {
			rhs.expr = "y"
		}
	}
	fmt.Fprintln(&b, lhs.setup)
	if left != right {
		fmt.Fprintln(&b, rhs.setup)
	}
	access := func(expr string, op byte) string {
		switch kind {
		case "field":
			expr = "(" + expr + ").n"
		case "array":
			expr = "(" + expr + ")[0]"
		case "call":
			if op == 'r' {
				return "read(&(" + expr + "))"
			}
			return "write(&(" + expr + "))"
		}
		if op == 'r' {
			return "println(" + expr + ")"
		}
		return expr + "++"
	}
	fmt.Fprintln(&b, "done := make(chan struct{})")
	fmt.Fprintf(&b, "go func(){ %s; close(done) }()\n", access(lhs.expr, ops[0]))
	if siblings {
		fmt.Fprintln(&b, "second := make(chan struct{})")
		fmt.Fprintf(&b, "go func(){ %s; close(second) }()\n<-second\n", access(rhs.expr, ops[1]))
	} else {
		fmt.Fprintln(&b, access(rhs.expr, ops[1]))
	}
	fmt.Fprintln(&b, "<-done\n}")
	return b.String()
}

// Keep a runnable copy with go test -run TestAliasMatrix -args -matrix-dir=...
// The optional output directory must be new to avoid overwriting user files.
func TestAliasMatrix(t *testing.T) {
	root := t.TempDir()
	if *matrixDir != "" {
		root = *matrixDir
		if err := os.Mkdir(root, 0755); err != nil {
			t.Fatal(err)
		}
	}
	write := matrixWriter(t, root)
	cases := map[string]string{}
	for _, kind := range []string{"int", "field", "array", "call"} {
		for _, pair := range []string{"parent", "sibling"} {
			for left := range accessPaths {
				for right := range accessPaths {
					for _, ops := range []string{"ww", "wr", "rw"} {
						name := strings.Join([]string{kind, pair, left, right, ops}, "_")
						write(name, aliasProgram(left, right, ops, kind, pair == "sibling", false))
						cases[name] = "shared memory"
					}
				}
			}
		}
	}
	checkVerdicts(t, root, cases, "./...")
}

// Check that ordinary read sharing and writes to separate allocations
// remain accepted. The existing captured-function check already refuses
// workers that call a captured function variable.
func TestAliasControls(t *testing.T) {
	root := t.TempDir()
	write := matrixWriter(t, root)
	cases := map[string]string{}
	for left := range accessPaths {
		if left == "fn" {
			continue
		}
		for right := range accessPaths {
			name := left + "_" + right
			write("reads_"+name, aliasProgram(left, right, "rr", "int", false, false))
			cases["reads_"+name] = ""
			if left != right {
				write("disjoint_"+name, aliasProgram(left, right, "ww", "int", false, true))
				cases["disjoint_"+name] = ""
			}
		}
	}
	checkVerdicts(t, root, cases, "./...")
}

func matrixWriter(t *testing.T, root string) func(string, string) {
	t.Helper()
	write := func(name, src string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module matrix.test\n\ngo 1.26.5\n")
	return func(name, src string) {
		t.Helper()
		if err := os.Mkdir(filepath.Join(root, name), 0755); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(name, "main.go"), src)
	}
}
