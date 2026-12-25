package hooks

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
	return filepath.Join(userHome, ".buddy", "hooks-trust", hex.EncodeToString(h[:])), workspace, nil
}

const projectHooksRelPath = ".buddy/hooks.json"

func readProjectFile(projectDir string) ([]byte, error) {
	root, err := os.OpenRoot(projectDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(projectHooksRelPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("project hooks config must be a regular file")
	}
	return root.ReadFile(projectHooksRelPath)
}

// TrustProject approves the current .buddy/hooks.json content for projectDir.
// Any subsequent modification to .buddy/hooks.json invalidates the approval until
// TrustProject is called again.
func TrustProject(projectDir, userHome string) error {
	trustMu.Lock()
	defer trustMu.Unlock()

	data, err := readProjectFile(projectDir)
	if err != nil {
		return err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("invalid project hooks config: %w", err)
	}

	path, workspace, err := trustPath(projectDir, userHome)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(data)
	record, err := json.Marshal(trustRecord{
		Workspace: workspace,
		Digest:    hex.EncodeToString(digest[:]),
	})
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".hooks-trust-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()

	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(record); err != nil {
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

// UntrustProject revokes the stored approval for projectDir's .buddy/hooks.json.
func UntrustProject(projectDir, userHome string) error {
	trustMu.Lock()
	defer trustMu.Unlock()

	path, _, err := trustPath(projectDir, userHome)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// IsProjectTrusted reports whether projectDir's current .buddy/hooks.json matches
// an explicit approval record stored under userHome/.buddy/hooks-trust/.
func IsProjectTrusted(projectDir, userHome string) bool {
	data, err := readProjectFile(projectDir)
	if err != nil {
		return false
	}
	return projectTrustedBytes(projectDir, userHome, data)
}

func projectTrustedBytes(projectDir, userHome string, data []byte) bool {
	trustMu.Lock()
	defer trustMu.Unlock()

	path, workspace, err := trustPath(projectDir, userHome)
	if err != nil {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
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
