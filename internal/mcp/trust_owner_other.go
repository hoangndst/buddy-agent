//go:build !unix

package mcp

import "os"

func trustOwnedByCurrentUser(os.FileInfo) bool { return true }
func trustSingleLink(os.FileInfo) bool         { return true }
