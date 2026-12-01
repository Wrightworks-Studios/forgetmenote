package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunPluginPackagesAntigravity(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "antigravity-companion")
	var out bytes.Buffer
	if err := runPlugin([]string{"package", "--origin", "https://notes.example.com", "--name", "Research", "--client", "antigravity", "--output", outDir}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != outDir {
		t.Fatalf("unexpected output: %q", out.String())
	}
	for _, rel := range []string{"plugin.json", "mcp_config.json", "skills/forgetmenote-workspace/SKILL.md", "skills/port-artifact/SKILL.md", "install.py"} {
		if _, err := os.Stat(filepath.Join(outDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
}
