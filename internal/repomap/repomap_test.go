package repomap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractGo(t *testing.T) {
	src := `package alpha

import "context"

// Service handles requests.
type Service interface {
	Run(ctx context.Context) error
	Stop() error
}

// Server implements Service.
type Server struct {
	addr string
}

const DefaultPort = 8080
var GlobalTimeout = 30
var hiddenFlag = false

func NewServer(addr string) *Server {
	return &Server{addr: addr}
}

func (s *Server) Run(ctx context.Context) error {
	_ = helper(ctx)
	return nil
}

func helper(ctx context.Context) error {
	return ctx.Err()
}
`
	fi, ok := ExtractFile("pkg/alpha/server.go", []byte(src))
	if !ok {
		t.Fatal("expected .go file to be supported")
	}
	if fi.Package != "alpha" {
		t.Fatalf("got package %q, want %q", fi.Package, "alpha")
	}
	if fi.Language != "go" {
		t.Fatalf("got language %q, want %q", fi.Language, "go")
	}

	sigs := make(map[string]Symbol)
	for _, s := range fi.Symbols {
		sigs[s.Name] = s
	}

	for _, want := range []string{"Service", "Server", "DefaultPort", "GlobalTimeout", "NewServer", "Run", "helper"} {
		if _, exists := sigs[want]; !exists {
			t.Errorf("missing expected symbol %q in %+v", want, fi.Symbols)
		}
	}
	if _, exists := sigs["hiddenFlag"]; exists {
		t.Errorf("unexported var hiddenFlag should not be extracted")
	}
	if got := sigs["NewServer"].Signature; got != "func NewServer(addr string) *Server" {
		t.Errorf("NewServer signature = %q", got)
	}
	if got := sigs["Run"].Signature; got != "func (s *Server) Run(ctx context.Context) error" {
		t.Errorf("Run signature = %q", got)
	}
	if sigs["Run"].Receiver != "*Server" {
		t.Errorf("Run receiver = %q, want *Server", sigs["Run"].Receiver)
	}
	if !strings.Contains(sigs["Service"].Signature, "interface") {
		t.Errorf("Service signature = %q, want interface", sigs["Service"].Signature)
	}
	if fi.Refs["helper"] == 0 {
		t.Errorf("expected reference to helper, got refs=%v", fi.Refs)
	}
}

func TestExtractTypeScriptAndJS(t *testing.T) {
	src := `
// comment should be ignored
export interface UserConfig {
  id: string;
}

export type Role = "admin" | "member";

export abstract class BaseHandler {
  handle(): void {}
}

export async function fetchUser(id: string): Promise<UserConfig> {
  return { id };
}

function internalHelper() {}
`
	fi, ok := ExtractFile("web/api.ts", []byte(src))
	if !ok {
		t.Fatal("expected .ts file to be supported")
	}
	names := symbolNameSet(fi.Symbols)
	for _, want := range []string{"UserConfig", "Role", "BaseHandler", "fetchUser", "internalHelper"} {
		if !names[want] {
			t.Errorf("missing TS symbol %q in %+v", want, fi.Symbols)
		}
	}
	if fi.Refs["UserConfig"] < 2 {
		t.Errorf("expected UserConfig ref count >= 2, got %d", fi.Refs["UserConfig"])
	}

	jsFi, ok := ExtractFile("web/util.jsx", []byte("export default function App() { return null; }\n"))
	if !ok || !symbolNameSet(jsFi.Symbols)["App"] {
		t.Fatalf("expected App extracted from .jsx, got ok=%v syms=%+v", ok, jsFi)
	}
}

func TestExtractPython(t *testing.T) {
	src := `
class Engine:
    def start(self, host: str) -> None:
        return None

    async def stop(self) -> None:
        return None

def run_all(engine: Engine) -> int:
    engine.start("localhost")
    return 0

def _private():
    pass
`
	fi, ok := ExtractFile("py/engine.py", []byte(src))
	if !ok {
		t.Fatal("expected .py file to be supported")
	}
	names := symbolNameSet(fi.Symbols)
	for _, want := range []string{"Engine", "start", "stop", "run_all", "_private"} {
		if !names[want] {
			t.Errorf("missing Python symbol %q in %+v", want, fi.Symbols)
		}
	}
	for _, s := range fi.Symbols {
		if s.Name == "_private" && s.Exported {
			t.Errorf("_private should not be marked exported")
		}
	}
}

func TestExtractRust(t *testing.T) {
	src := `
pub struct Router {
    routes: usize,
}

pub enum Method {
    Get,
    Post,
}

pub trait Handler {
    fn handle(&self);
}

impl Router {
    pub async fn dispatch(&self, m: Method) -> bool {
        true
    }
}

pub(crate) fn helper() {}
`
	fi, ok := ExtractFile("src/router.rs", []byte(src))
	if !ok {
		t.Fatal("expected .rs file to be supported")
	}
	names := symbolNameSet(fi.Symbols)
	for _, want := range []string{"Router", "Method", "Handler", "dispatch", "helper"} {
		if !names[want] {
			t.Errorf("missing Rust symbol %q in %+v", want, fi.Symbols)
		}
	}
}

func TestRankFilesPersonalizedPageRank(t *testing.T) {
	core := &FileInfo{
		Path:     "core.go",
		Language: "go",
		Symbols:  []Symbol{{Name: "CoreEngine", Kind: "struct", Exported: true, Line: 1}},
		Refs:     map[string]int{},
	}
	callerA := &FileInfo{
		Path:     "caller_a.go",
		Language: "go",
		Symbols:  []Symbol{{Name: "CallerA", Kind: "func", Exported: true, Line: 1}},
		Refs:     map[string]int{"CoreEngine": 5},
	}
	callerB := &FileInfo{
		Path:     "caller_b.go",
		Language: "go",
		Symbols:  []Symbol{{Name: "CallerB", Kind: "func", Exported: true, Line: 1}},
		Refs:     map[string]int{"CoreEngine": 5},
	}
	island := &FileInfo{
		Path:     "island.go",
		Language: "go",
		Symbols:  []Symbol{{Name: "IslandFunc", Kind: "func", Exported: true, Line: 1}},
		Refs:     map[string]int{},
	}

	// Without focus: core.go receives incoming edges from both callers and should rank #1.
	ranked := RankFiles([]*FileInfo{island, callerA, callerB, core}, RankOptions{})
	if len(ranked) != 4 {
		t.Fatalf("got %d ranked files, want 4", len(ranked))
	}
	if ranked[0].Path != "core.go" {
		t.Errorf("expected core.go first without focus, got %s (scores: %+v)", ranked[0].Path, ranked)
	}

	// With focus on island.go: island.go must be heavily boosted to #1.
	focused := RankFiles([]*FileInfo{island, callerA, callerB, core}, RankOptions{
		FocusFiles: []string{"island.go"},
	})
	if focused[0].Path != "island.go" {
		t.Errorf("expected focused island.go first, got %s (scores: %+v)", focused[0].Path, focused)
	}
	if !focused[0].Focused {
		t.Errorf("expected island.go to have Focused=true")
	}
}

func TestBuildTokenBudgetAndElision(t *testing.T) {
	ws := t.TempDir()
	var sb strings.Builder
	sb.WriteString("package big\n\n")
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&sb, "func FunctionNumber%02d(input string, count int) (string, error) { return input, nil }\n", i)
	}
	writeTestFile(t, ws, "big.go", []byte(sb.String()))

	maxTokens := 120
	out, err := Build(context.Background(), Options{
		Workspace: ws,
		MaxTokens: maxTokens,
	})
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}
	if len(out) > maxTokens*CharsPerToken {
		t.Errorf("output length %d exceeds budget %d", len(out), maxTokens*CharsPerToken)
	}
	if !strings.Contains(out, "big.go:") {
		t.Errorf("expected file header big.go:, got:\n%s", out)
	}
	if !strings.Contains(out, "│ ") {
		t.Errorf("expected Aider-style │ prefix, got:\n%s", out)
	}
	if !strings.Contains(out, "⋮") {
		t.Errorf("expected Aider-style ⋮ elision marker, got:\n%s", out)
	}
}

func TestBuildSkipsIgnoredHiddenBinaryAndLarge(t *testing.T) {
	ws := t.TempDir()
	writeTestFile(t, ws, ".gitignore", []byte("ignored.go\ngenerated/\n"))
	writeTestFile(t, ws, "keep.go", []byte("package main\nfunc KeepMe() {}\n"))
	writeTestFile(t, ws, "ignored.go", []byte("package main\nfunc IgnoredFile() {}\n"))
	writeTestFile(t, ws, "generated/gen.go", []byte("package gen\nfunc Generated() {}\n"))
	writeTestFile(t, ws, ".hidden/secret.go", []byte("package h\nfunc Hidden() {}\n"))
	writeTestFile(t, ws, "node_modules/pkg/index.js", []byte("export function NodeMod() {}\n"))
	writeTestFile(t, ws, "vendor/lib/lib.go", []byte("package lib\nfunc Vendored() {}\n"))
	writeTestFile(t, ws, "bin/tool.go", []byte("package bin\nfunc BinFile() {}\n"))
	writeTestFile(t, ws, "binary.go", []byte("package main\nfunc Binary() {}\x00\x01"))
	large := append([]byte("package main\nfunc TooLarge() {}\n// "), bytes.Repeat([]byte("a"), MaxFileSize+100)...)
	writeTestFile(t, ws, "large.go", large)

	out, err := Build(context.Background(), Options{Workspace: ws})
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}
	if !strings.Contains(out, "KeepMe") {
		t.Errorf("expected KeepMe in output, got:\n%s", out)
	}
	for _, forbidden := range []string{"IgnoredFile", "Generated", "Hidden", "NodeMod", "Vendored", "BinFile", "Binary", "TooLarge"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("expected %s to be skipped, got:\n%s", forbidden, out)
		}
	}
}

func TestBuildOpenRootConfinement(t *testing.T) {
	parent := t.TempDir()
	ws := filepath.Join(parent, "ws")
	outside := filepath.Join(parent, "outside")
	writeTestFile(t, ws, "inside.go", []byte("package ws\nfunc Inside() {}\n"))
	writeTestFile(t, outside, "secret.go", []byte("package out\nfunc Secret() {}\n"))

	if _, err := Build(context.Background(), Options{Workspace: ws, Subdir: "../outside"}); err == nil {
		t.Fatal("expected error for escaping relative subdir")
	}
	if _, err := Build(context.Background(), Options{Workspace: ws, Subdir: outside}); err == nil {
		t.Fatal("expected error for escaping absolute subdir")
	}
}

func TestRepoMapTool(t *testing.T) {
	ws := t.TempDir()
	writeTestFile(t, ws, "a.go", []byte("package a\ntype Alpha struct{}\nfunc UseAlpha(a Alpha) {}\n"))
	writeTestFile(t, ws, "sub/b.go", []byte("package b\nfunc Beta() error { return nil }\n"))

	tool := NewRepoMapTool(ws)
	if tool.Name() != "repo_map" {
		t.Fatalf("Name() = %q, want repo_map", tool.Name())
	}
	if !tool.ReadOnly() {
		t.Fatal("ReadOnly() = false, want true")
	}
	if tool.Parameters() == nil {
		t.Fatal("Parameters() returned nil")
	}

	// Empty args should succeed.
	out, err := tool.Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("Execute(nil) failed: %v", err)
	}
	if !strings.Contains(out, "Alpha") || !strings.Contains(out, "Beta") {
		t.Errorf("expected Alpha and Beta in output, got:\n%s", out)
	}

	// Subdir + focus_files + max_tokens.
	raw, _ := json.Marshal(map[string]any{
		"path":        "sub",
		"focus_files": []string{"sub/b.go"},
		"max_tokens":  512,
	})
	subOut, err := tool.Execute(context.Background(), raw)
	if err != nil {
		t.Fatalf("Execute(sub) failed: %v", err)
	}
	if !strings.Contains(subOut, "Beta") || strings.Contains(subOut, "Alpha") {
		t.Errorf("expected only Beta for subdir=sub, got:\n%s", subOut)
	}
}

func writeTestFile(t *testing.T, root, rel string, content []byte) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

func symbolNameSet(syms []Symbol) map[string]bool {
	m := make(map[string]bool, len(syms))
	for _, s := range syms {
		m[s.Name] = true
	}
	return m
}
