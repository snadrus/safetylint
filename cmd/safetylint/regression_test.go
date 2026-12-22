package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Keep these examples runnable with go run -race ./testdata/<name>.
// CI checks the verdict without relying on any particular scheduling.
func TestSafetyVerdicts(t *testing.T) {
	cases := map[string]string{
		"after":               "shared memory",
		"atomiccell":          "shared memory",
		"atomicplain":         "shared memory",
		"atomicread":          "shared memory",
		"atomicreadplain":     "shared memory",
		"atomicwrite":         "shared memory",
		"atomicwriteplain":    "shared memory",
		"baseline":            "",
		"buf":                 "shared memory",
		"chanvar":             "shared memory",
		"closure":             "shared memory",
		"control":             "shared memory",
		"copymu":              "shared memory",
		"generated":           "shared memory",
		"genunsafe":           "is not verified",
		"glob":                "write to package global",
		"httpfield":           "shared memory",
		"iface":               "shared memory",
		"interface":           "shared memory",
		"late":                "shared memory",
		"lookalike_websocket": "shared memory",
		"mixed":               "shared memory",
		"mu":                  "shared memory",
		"mutexvar":            "shared memory",
		"newchan":             "shared memory",
		"nomu":                "shared memory",
		"once":                "write to package global",
		"oncestart":           "write to package global",
		"ptrfield":            "shared memory",
		"ptrread":             "shared memory",
		"ptrwrite":            "shared memory",
		"reader":              "shared memory",
		"reflect":             "shared memory",
		"safely":              "",
		"selectcase":          "channel receive",
		"selectsend":          "channel send",
		"slicealias":          "shared memory",
		"token":               "shared memory",
		"wggo":                "shared memory",
		"wrongwg":             "shared memory",
	}
	// Target only the importing command for glob. A diagnostic from
	// linting its library as a separate root would mask a missed import.
	var targets []string
	for name := range cases {
		targets = append(targets, "./"+name)
	}
	checkVerdicts(t, "testdata", cases, targets...)
}

// Load the packages in one invocation so the SSA of common dependencies
// is built once. Require an actual diagnostic for every expected rejection.
func checkVerdicts(t *testing.T, root string, cases map[string]string, targets ...string) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "safetylint.exe")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.Command(exe, targets...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off")
	wantExit := 0
	for _, want := range cases {
		if want != "" {
			wantExit = 3
			break
		}
	}
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantExit {
		t.Fatalf("expected exit %d, got %v\n%s", wantExit, err, out)
	}
	diagnostics := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		file, _, ok := strings.Cut(filepath.ToSlash(line), "/main.go:")
		name := filepath.Base(file)
		if _, known := cases[name]; !known || !ok {
			t.Fatalf("unexpected analyzer output: %s", line)
		}
		diagnostics[name] += line + "\n"
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			got := diagnostics[name]
			if want == "" && got != "" {
				t.Errorf("expected clean run, got %s", got)
			}
			if want != "" && !strings.Contains(got, want) {
				t.Errorf("expected diagnostic containing %q, got %q", want, got)
			}
		})
	}
}
