package repomap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildExtractsGoTSPythonRustAndRanksByReferences(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel, content string) {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("cmd/main.go", `package main

func main() {
	_ = NewEngine()
}
`)
	mustWrite("pkg/engine.go", `package pkg

type Engine struct {
	Name string
}

func NewEngine() *Engine { return &Engine{} }
func (e *Engine) Run(input string) error { return nil }
`)
	mustWrite("pkg/engine_test.go", `package pkg
func TestEngine() {}
`)
	mustWrite("web/app.ts", `export interface SessionConfig {
	token: string
}
export async function connectSession(cfg: SessionConfig): Promise<void> {}
`)
	mustWrite("scripts/worker.py", `class JobRunner:
    def execute(self, job_id: str) -> bool:
        return True
`)
	mustWrite("native/lib.rs", `pub struct Parser {}
pub fn parse_tokens(src: &str) -> Vec<String> { vec![] }
`)

	out := Build(root, Options{MaxChars: 8000})
	for _, want := range []string{
		"pkg/engine.go",
		"type Engine struct",
		"func NewEngine() *Engine",
		"func (*Engine) Run(input string) error",
		"web/app.ts",
		"export interface SessionConfig",
		"export async function connectSession",
		"scripts/worker.py",
		"class JobRunner",
		"def execute(self, job_id: str) -> bool",
		"native/lib.rs",
		"pub struct Parser",
		"pub fn parse_tokens",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("repo map missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "engine_test.go") {
		t.Fatalf("repo map should skip test files by default:\n%s", out)
	}

	// Query boost pushes matching file to the top.
	queried := Build(root, Options{Query: "connectSession", MaxChars: 4000})
	firstLine := strings.SplitN(queried, "\n", 2)[0]
	if firstLine != "web/app.ts" {
		t.Fatalf("query boost first file = %q, want web/app.ts\n%s", firstLine, queried)
	}

	// SubPath zooms strictly into scripts/.
	sub := Build(root, Options{SubPath: "scripts", MaxChars: 4000})
	if !strings.Contains(sub, "worker.py") || strings.Contains(sub, "engine.go") {
		t.Fatalf("SubPath filter failed:\n%s", sub)
	}
}
