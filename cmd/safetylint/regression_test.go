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
		"baseline":   "",
		"control":    "shared memory",
		"once":       "write to package global",
		"oncestart":  "write to package global",
		"late":       "shared memory",
		"wrongwg":    "shared memory",
		"wggo":       "shared memory",
		"after":      "shared memory",
		"token":      "shared memory",
		"selectcase": "channel receive",
		"selectsend": "channel send",
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(exe, "./...")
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
