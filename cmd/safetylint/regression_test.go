package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Keep these examples runnable with go run -race ./testdata/<name>.
// CI checks the verdict without relying on any particular scheduling.
func TestSafetyVerdicts(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "safetylint.exe")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cases := map[string]string{
		"after":            "shared memory",
		"atomiccell":       "shared memory",
		"atomicplain":      "shared memory",
		"atomicread":       "shared memory",
		"atomicreadplain":  "shared memory",
		"atomicwrite":      "shared memory",
		"atomicwriteplain": "shared memory",
		"baseline":         "",
		"buf":              "shared memory",
		"chanvar":          "shared memory",
		"closure":          "shared memory",
		"control":          "shared memory",
		"copymu":           "shared memory",
		"generated":        "shared memory",
		"genunsafe":        "is not verified",
		"glob":             "write to package global",
		"httpfield":        "shared memory",
		"iface":            "shared memory",
		"interface":        "shared memory",
		"late":             "shared memory",
		"mixed":            "shared memory",
		"mu":               "shared memory",
		"mutexvar":         "shared memory",
		"newchan":          "shared memory",
		"nomu":             "shared memory",
		"once":             "write to package global",
		"oncestart":        "write to package global",
		"ptrfield":         "shared memory",
		"ptrread":          "shared memory",
		"ptrwrite":         "shared memory",
		"reader":           "shared memory",
		"reflect":          "shared memory",
		"safely":           "",
		"selectcase":       "channel receive",
		"selectsend":       "channel send",
		"slicealias":       "shared memory",
		"token":            "shared memory",
		"wggo":             "shared memory",
		"wrongwg":          "shared memory",
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			pattern := "./..."
			// Require the importing command alone to fail.
			if name == "glob" {
				pattern = "."
			}
			cmd := exec.Command(exe, pattern)
			cmd.Dir = filepath.Join("testdata", name)
			out, err := cmd.CombinedOutput()
			if want == "" {
				if err != nil || len(out) != 0 {
					t.Fatalf("expected clean run, got %v\n%s", err, out)
				}
				return
			}
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 3 || !strings.Contains(string(out), want) {
				t.Fatalf("expected diagnostic containing %q, got %v\n%s", want, err, out)
			}
		})
	}
}
