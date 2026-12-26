//go:build windows

package security

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	authTokenMu   sync.RWMutex
	authTokenPath string
)

const maxAuthTokenBytes = 1024

// SetAuthTokenPath configures the ephemeral token file used by VerifyPeerCredentials on Windows.
func SetAuthTokenPath(path string) {
	authTokenMu.Lock()
	authTokenPath = strings.TrimSpace(path)
	authTokenMu.Unlock()
}

// VerifyPeerCredentials validates peer connection security on Windows using the
// configured ephemeral auth token file (written with 0600 permissions).
// Because AF_UNIX on Windows lacks SO_PEERCRED, verification fails closed if
// no token file is configured or the peer does not present the matching token.
func VerifyPeerCredentials(conn net.Conn) error {
	if conn == nil {
		return errors.New("connection is nil")
	}
	authTokenMu.RLock()
	tokenPath := authTokenPath
	authTokenMu.RUnlock()
	if tokenPath == "" {
		return errors.New("windows daemon auth token path is not configured")
	}
	expectedToken, err := ReadAuthToken(tokenPath)
	if err != nil {
		return fmt.Errorf("read expected auth token: %w", err)
	}
	return VerifyAuthToken(conn, expectedToken)
}

// ReadAuthToken loads and validates a non-empty auth token from tokenPath.
func ReadAuthToken(tokenPath string) (string, error) {
	data, err := os.ReadFile(tokenPath)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("auth token file is empty")
	}
	return token, nil
}

// VerifyAuthToken reads a single line auth token from conn and compares it in
// constant time against expectedToken.
func VerifyAuthToken(conn net.Conn, expectedToken string) error {
	if conn == nil {
		return errors.New("connection is nil")
	}
	expectedToken = strings.TrimSpace(expectedToken)
	if expectedToken == "" {
		return errors.New("expected auth token is empty")
	}
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return fmt.Errorf("set auth read deadline: %w", err)
	}
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()

	line, err := bufio.NewReader(io.LimitReader(conn, maxAuthTokenBytes)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read peer auth token: %w", err)
	}
	presented := strings.TrimSpace(line)
	if presented == "" {
		return errors.New("peer did not present auth token")
	}
	if subtle.ConstantTimeCompare([]byte(presented), []byte(expectedToken)) != 1 {
		return errors.New("peer auth token mismatch")
	}
	return nil
}

// GenerateAuthToken creates and writes a cryptographically secure ephemeral token
// with 0600 permissions and registers tokenPath for VerifyPeerCredentials.
func GenerateAuthToken(tokenPath string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0700); err != nil {
		return "", err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := hex.EncodeToString(b)
	if err := os.WriteFile(tokenPath, []byte(token+"\n"), 0600); err != nil {
		return "", fmt.Errorf("failed to write auth token: %w", err)
	}
	SetAuthTokenPath(tokenPath)
	return token, nil
}
