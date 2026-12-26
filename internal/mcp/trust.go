package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// trustMu keeps approval creation and revocation ordered within this process.
// The on-disk operation itself is an atomic rename, so readers never see a
// partially written record.
var trustMu sync.Mutex

type trustRecord struct {
	Workspace string `json:"workspace"`
	Digest    string `json:"digest"`
}

func canonicalWorkspace(projectDir string) (string, error) {
	if strings.TrimSpace(projectDir) == "" {
		return "", fmt.Errorf("project directory is required")
	}
	abs, err := filepath.Abs(projectDir)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

func trustPath(projectDir, userHome string) (string, string, error) {
	if strings.TrimSpace(userHome) == "" {
		return "", "", fmt.Errorf("user home is required")
	}
	workspace, err := canonicalWorkspace(projectDir)
	if err != nil {
		return "", "", err
	}
	h := sha256.Sum256([]byte(workspace))
	return filepath.Join(userHome, ".buddy", "mcp-trust", hex.EncodeToString(h[:])), workspace, nil
}

// TrustProject approves the current project MCP file for this workspace.
func TrustProject(projectDir, userHome string) error {
	trustMu.Lock()
	defer trustMu.Unlock()
	config, err := readProjectFile(filepath.Join(projectDir, ".buddy", "mcp.json"))
	if err != nil {
		return err
	}
	var cfg Config
	if err := json.Unmarshal(config, &cfg); err != nil {
		return fmt.Errorf("invalid project mcp config: %w", err)
	}
	path, workspace, err := trustPath(projectDir, userHome)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(config)
	data, err := json.Marshal(trustRecord{Workspace: workspace, Digest: hex.EncodeToString(digest[:])})
	if err != nil {
		return err
	}
	if err := ensurePrivateTrustDir(userHome, true); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".trust-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// UntrustProject removes this workspace’s MCP approval.
func UntrustProject(projectDir, userHome string) error {
	trustMu.Lock()
	defer trustMu.Unlock()
	path, _, err := trustPath(projectDir, userHome)
	if err != nil {
		return err
	}
	if err := ensurePrivateTrustDir(userHome, false); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func projectTrusted(projectDir, userHome string, data []byte) bool {
	trustMu.Lock()
	defer trustMu.Unlock()
	path, workspace, err := trustPath(projectDir, userHome)
	if err != nil {
		return false
	}
	if err := ensurePrivateTrustDir(userHome, false); err != nil {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || !trustOwnedByCurrentUser(info) || !trustSingleLink(info) {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var record trustRecord
	if json.Unmarshal(b, &record) != nil || record.Workspace != workspace {
		return false
	}
	digest := sha256.Sum256(data)
	return record.Digest == hex.EncodeToString(digest[:])
}

func ensurePrivateTrustDir(userHome string, create bool) error {
	if strings.TrimSpace(userHome) == "" {
		return fmt.Errorf("user home is required")
	}
	if create {
		if err := os.MkdirAll(userHome, 0700); err != nil {
			return err
		}
	}
	if err := checkTrustDirectory(userHome, 0); err != nil {
		return err
	}
	base := filepath.Join(userHome, ".buddy")
	dir := filepath.Join(base, "mcp-trust")
	if create {
		if err := os.Mkdir(base, 0700); err != nil && !os.IsExist(err) {
			return err
		}
	}
	if err := checkTrustDirectory(base, 0022); err != nil {
		return err
	}
	if create {
		if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			return err
		}
	}
	if err := checkTrustDirectory(dir, 0077); err != nil {
		return err
	}
	return nil
}

func checkTrustDirectory(path string, forbidden os.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("trust storage path is not a directory: %s", path)
	}
	if info.Mode().Perm()&forbidden != 0 {
		return fmt.Errorf("trust storage directory has unsafe permissions: %s", path)
	}
	if !trustOwnedByCurrentUser(info) {
		return fmt.Errorf("trust storage directory has unsafe owner: %s", path)
	}
	return nil
}
