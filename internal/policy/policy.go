// Package policy defines the execution capabilities selected by a Buddy client.
package policy

import "fmt"

// Policy defines the sandbox, approval and tool network settings.
type Policy struct {
	Sandbox  string `json:"sandbox,omitempty"`
	Approval string `json:"approval,omitempty"`
	Network  string `json:"network,omitempty"`
}

// Defaults fills unspecified settings and returns a copy.
func (p Policy) Defaults() Policy {
	if p.Sandbox == "" {
		p.Sandbox = "full-access"
	}
	if p.Approval == "" {
		p.Approval = "always"
	}
	if p.Network == "" {
		p.Network = "enabled"
	}
	return p
}

// Validate rejects unsupported settings.
func (p Policy) Validate() error {
	p = p.Defaults()
	if p.Approval == "yolo" && (p.Sandbox != "full-access" || p.Network != "enabled") {
		return fmt.Errorf("yolo requires full-access sandbox and enabled network")
	}
	switch p.Sandbox {
	case "read-only", "workspace-write", "full-access":
	default:
		return fmt.Errorf("invalid sandbox %q (read-only, workspace-write, full-access)", p.Sandbox)
	}
	switch p.Approval {
	case "always", "on-request", "never", "yolo":
	default:
		return fmt.Errorf("invalid approval %q (always, on-request, never)", p.Approval)
	}
	switch p.Network {
	case "disabled", "enabled":
	default:
		return fmt.Errorf("invalid network %q (disabled, enabled)", p.Network)
	}
	return nil
}

// ExternalTools reports whether unconfined subprocesses and remote servers may start.
// A sandboxed shell is evaluated separately and cannot use the host execution path.
func (p Policy) ExternalTools() bool {
	p = p.Defaults()
	return p.Validate() == nil && p.Sandbox == "full-access" && p.Network == "enabled" && p.Approval != "never"
}

// FullAccess reports whether tool calls bypass approval while retaining host access.
func (p Policy) FullAccess() bool {
	p = p.Defaults()
	return p.Approval == "yolo" && p.Sandbox == "full-access" && p.Network == "enabled"
}
