//go:build linux || darwin

// Package security provides peer credential verification across platforms.
package security

import (
	"fmt"
	"net"
	"os"
)

// VerifyPeerCredentials verifies that the peer connecting over UDS belongs to the same UID.
func VerifyPeerCredentials(conn net.Conn) error {
	return verifyPeerUID(conn, uint32(os.Geteuid()))
}

func verifyPeerUID(conn net.Conn, expectedUID uint32) error {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("connection is not a unix socket")
	}

	rawConn, err := unixConn.SyscallConn()
	if err != nil {
		return fmt.Errorf("failed to get raw syscall conn: %w", err)
	}

	var uid uint32
	var credErr error
	err = rawConn.Control(func(fd uintptr) { uid, credErr = peerUID(int(fd)) })
	if err != nil {
		return fmt.Errorf("read socket credentials: %w", err)
	}
	if credErr != nil {
		return fmt.Errorf("read peer UID: %w", credErr)
	}
	if uid != expectedUID {
		return fmt.Errorf("peer UID %d does not match local UID %d", uid, expectedUID)
	}
	return nil
}
