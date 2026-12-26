package mcp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProjectTrustBindsBytesAndWorkspace(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	a := filepath.Join(root, "a")
	b := filepath.Join(root, "b")
	for _, dir := range []string{a, b} {
		if err := os.MkdirAll(filepath.Join(dir, ".buddy"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	data := []byte(`{"mcpServers":{"one":{"command":"x"}}}`)
	if err := os.WriteFile(filepath.Join(a, ".buddy", "mcp.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := TrustProject(a, home); err != nil {
		t.Fatal(err)
	}
	if !projectTrusted(a, home, data) {
		t.Fatal("expected trusted config")
	}
	if projectTrusted(a, home, append(data, ' ')) {
		t.Fatal("changed bytes remained trusted")
	}
	if projectTrusted(b, home, data) {
		t.Fatal("same bytes in another workspace trusted")
	}
	if err := UntrustProject(a, home); err != nil {
		t.Fatal(err)
	}
	if projectTrusted(a, home, data) {
		t.Fatal("revoked config remained trusted")
	}
}

func TestTrustProjectRejectsInvalidJSONAndMissingHome(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.MkdirAll(filepath.Join(project, ".buddy"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, ".buddy", "mcp.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := TrustProject(project, filepath.Join(root, "home")); err == nil {
		t.Fatal("invalid JSON accepted")
	}
	if err := os.WriteFile(path, []byte(`{"mcpServers":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := TrustProject(project, ""); err == nil {
		t.Fatal("missing home accepted")
	}
}

func TestTrustStorageUsesPrivateModes(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(project, ".buddy"), 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"mcpServers":{}}`)
	if err := os.WriteFile(filepath.Join(project, ".buddy", "mcp.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := TrustProject(project, home); err != nil {
		t.Fatal(err)
	}
	path, _, err := trustPath(project, home)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Dir(path), filepath.Dir(filepath.Dir(path)), path} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0077 != 0 {
			t.Errorf("%s has non-private mode %o", p, info.Mode().Perm())
		}
	}
}

func TestTrustStorageRejectsSymlinkedDirectory(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(project, ".buddy"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".buddy", "mcp.json"), []byte(`{"mcpServers":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "outside")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(home, ".buddy")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := TrustProject(project, home); err == nil {
		t.Fatal("accepted symlinked trust directory")
	}
}

func TestProjectTrustedRejectsUnsafeParentsAndLinks(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(project, ".buddy"), 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"mcpServers":{}}`)
	if err := os.WriteFile(filepath.Join(project, ".buddy", "mcp.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := TrustProject(project, home); err != nil {
		t.Fatal(err)
	}
	path, _, err := trustPath(project, home)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Dir(filepath.Dir(path))
	dir := filepath.Dir(path)
	if err := os.Chmod(base, 0755); err != nil {
		t.Fatal(err)
	}
	if !projectTrusted(project, home, data) {
		t.Fatal("owned non-writable .buddy should be accepted")
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if projectTrusted(project, home, data) {
		t.Fatal("accepted permissive trust directory")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	record, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, filepath.Base(path)), record, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if projectTrusted(project, home, data) {
		t.Fatal("accepted symlinked trust parent")
	}
}

func TestProjectTrustedRejectsHardLinkedRecord(t *testing.T) {
	root := t.TempDir()
	project, home := filepath.Join(root, "project"), filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(project, ".buddy"), 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"mcpServers":{}}`)
	if err := os.WriteFile(filepath.Join(project, ".buddy", "mcp.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := TrustProject(project, home); err != nil {
		t.Fatal(err)
	}
	path, _, err := trustPath(project, home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, filepath.Join(root, "second-link")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if projectTrusted(project, home, data) {
		t.Fatal("accepted hard-linked trust record")
	}
}
