//go:build linux && (amd64 || arm64)

package subprocess

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/hoangndst/buddy-agent/internal/execenv"
)

// Linux Landlock ABI constants (linux/landlock.h).
const (
	landlockCreateRulesetVersion = 1 << 0
	landlockRulePathBeneath      = 1

	// ABI v1 filesystem access rights.
	landlockAccessFSExecute    uint64 = 1 << 0
	landlockAccessFSWriteFile  uint64 = 1 << 1
	landlockAccessFSReadFile   uint64 = 1 << 2
	landlockAccessFSReadDir    uint64 = 1 << 3
	landlockAccessFSRemoveDir  uint64 = 1 << 4
	landlockAccessFSRemoveFile uint64 = 1 << 5
	landlockAccessFSMakeChar   uint64 = 1 << 6
	landlockAccessFSMakeDir    uint64 = 1 << 7
	landlockAccessFSMakeReg    uint64 = 1 << 8
	landlockAccessFSMakeSock   uint64 = 1 << 9
	landlockAccessFSMakeFIFO   uint64 = 1 << 10
	landlockAccessFSMakeBlock  uint64 = 1 << 11
	landlockAccessFSMakeSym    uint64 = 1 << 12

	// ABI v2+ filesystem access rights.
	landlockAccessFSRefer uint64 = 1 << 13
	// ABI v3+ filesystem access rights.
	landlockAccessFSTruncate uint64 = 1 << 14

	landlockAccessFSV1Mask uint64 = landlockAccessFSExecute |
		landlockAccessFSWriteFile |
		landlockAccessFSReadFile |
		landlockAccessFSReadDir |
		landlockAccessFSRemoveDir |
		landlockAccessFSRemoveFile |
		landlockAccessFSMakeChar |
		landlockAccessFSMakeDir |
		landlockAccessFSMakeReg |
		landlockAccessFSMakeSock |
		landlockAccessFSMakeFIFO |
		landlockAccessFSMakeBlock |
		landlockAccessFSMakeSym

	landlockAccessFSReadOnly uint64 = landlockAccessFSExecute |
		landlockAccessFSReadFile |
		landlockAccessFSReadDir
)

const (
	landlockExecEnv      = "BUDDY_LANDLOCK_EXEC"
	landlockWorkspaceEnv = "BUDDY_LANDLOCK_WORKSPACE"
	landlockReadOnlyEnv  = "BUDDY_LANDLOCK_READONLY"
	landlockCommandEnv   = "BUDDY_LANDLOCK_CMD"
)

func init() {
	if os.Getenv(landlockExecEnv) != "1" {
		return
	}
	workspace := os.Getenv(landlockWorkspaceEnv)
	readOnly := os.Getenv(landlockReadOnlyEnv) == "1"
	command := os.Getenv(landlockCommandEnv)

	if err := ApplyLandlock(workspace, readOnly); err != nil {
		fmt.Fprintf(os.Stderr, "buddy landlock: %v\n", err)
		os.Exit(126)
	}

	cleanEnv := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case landlockExecEnv, landlockWorkspaceEnv, landlockReadOnlyEnv, landlockCommandEnv:
			continue
		}
		cleanEnv = append(cleanEnv, kv)
	}

	shellBin := "/bin/bash"
	if _, err := os.Stat(shellBin); err != nil {
		shellBin = "/bin/sh"
		if err := unix.Exec(shellBin, []string{shellBin, "-c", command}, cleanEnv); err != nil {
			fmt.Fprintf(os.Stderr, "buddy landlock exec %s: %v\n", shellBin, err)
			os.Exit(126)
		}
		return
	}
	if err := unix.Exec(shellBin, []string{shellBin, "--noprofile", "--norc", "-c", command}, cleanEnv); err != nil {
		fmt.Fprintf(os.Stderr, "buddy landlock exec %s: %v\n", shellBin, err)
		os.Exit(126)
	}
}

type landlockRulesetAttr struct {
	HandledAccessFS uint64
}

type landlockRule struct {
	Path   string
	Access uint64
}

// LandlockABI returns the highest Linux Landlock ABI version supported by the
// running kernel, or 0 if Landlock is unavailable or disabled.
func LandlockABI() int {
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, landlockCreateRulesetVersion)
	if errno != 0 {
		return 0
	}
	return int(abi)
}

// handledAccessFS returns the filesystem access bitmask handled for the given Landlock ABI.
func handledAccessFS(abi int) uint64 {
	if abi <= 0 {
		return 0
	}
	mask := landlockAccessFSV1Mask
	if abi >= 2 {
		mask |= landlockAccessFSRefer
	}
	if abi >= 3 {
		mask |= landlockAccessFSTruncate
	}
	return mask
}

// landlockRules constructs the ordered list of filesystem access rules for a
// Landlock sandbox: read-only system directories, write access to /dev/null
// for standard redirections, and workspace read-only or read-write per policy.
func landlockRules(workspace string, readOnly bool, abi int) []landlockRule {
	handled := handledAccessFS(abi)
	roAccess := landlockAccessFSReadOnly & handled

	rules := []landlockRule{
		{Path: "/usr", Access: roAccess},
		{Path: "/bin", Access: roAccess},
		{Path: "/lib", Access: roAccess},
		{Path: "/lib64", Access: roAccess},
		{Path: "/etc", Access: roAccess},
		{Path: "/proc", Access: roAccess},
		{Path: "/dev", Access: roAccess},
	}

	devNullAccess := landlockAccessFSReadFile | landlockAccessFSWriteFile
	if abi >= 3 {
		devNullAccess |= landlockAccessFSTruncate
	}
	rules = append(rules, landlockRule{Path: "/dev/null", Access: devNullAccess & handled})

	if workspace != "" {
		wsAccess := handled
		if readOnly {
			wsAccess = roAccess
		}
		rules = append(rules, landlockRule{Path: workspace, Access: wsAccess})
	}
	return rules
}

// ApplyLandlock restricts the calling process and its future descendants using
// Linux Landlock LSM filesystem rules. Read-only system directories are
// permitted, and workspace is granted read-only or full read/write access
// according to readOnly.
func ApplyLandlock(workspace string, readOnly bool) error {
	abi := LandlockABI()
	if abi <= 0 {
		return errors.New("landlock is not supported by this kernel")
	}
	if workspace == "" {
		return errors.New("landlock workspace is required")
	}
	absWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		return fmt.Errorf("resolve landlock workspace: %w", err)
	}
	info, err := os.Stat(absWorkspace)
	if err != nil {
		return fmt.Errorf("stat landlock workspace: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("landlock workspace %q is not a directory", absWorkspace)
	}

	handled := handledAccessFS(abi)
	attr := landlockRulesetAttr{HandledAccessFS: handled}
	rulesetFD, _, errno := unix.Syscall(
		unix.SYS_LANDLOCK_CREATE_RULESET,
		uintptr(unsafe.Pointer(&attr)),
		unsafe.Sizeof(attr),
		0,
	)
	if errno != 0 {
		return fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	defer func() { _ = unix.Close(int(rulesetFD)) }()

	for _, rule := range landlockRules(absWorkspace, readOnly, abi) {
		if err := addLandlockPathRule(int(rulesetFD), rule.Path, rule.Access); err != nil {
			if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) {
				continue
			}
			return fmt.Errorf("landlock_add_rule(%q): %w", rule.Path, err)
		}
	}

	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", err)
	}

	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, rulesetFD, 0, 0); errno != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", errno)
	}
	return nil
}

// addLandlockPathRule adds a LANDLOCK_RULE_PATH_BENEATH rule for path.
// The kernel struct landlock_path_beneath_attr is packed (12 bytes: uint64 + int32).
func addLandlockPathRule(rulesetFD int, path string, allowed uint64) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()

	// If path is a regular file (e.g. /dev/null), mask off directory-only rights.
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		fileMask := landlockAccessFSExecute | landlockAccessFSWriteFile | landlockAccessFSReadFile | landlockAccessFSTruncate
		allowed &= fileMask
		if allowed == 0 {
			return nil
		}
	}

	var buf [12]byte
	binary.NativeEndian.PutUint64(buf[0:8], allowed)
	binary.NativeEndian.PutUint32(buf[8:12], uint32(int32(fd)))

	_, _, errno := unix.Syscall6(
		unix.SYS_LANDLOCK_ADD_RULE,
		uintptr(rulesetFD),
		landlockRulePathBeneath,
		uintptr(unsafe.Pointer(&buf[0])),
		0,
		0,
		0,
	)
	if errno != 0 {
		return errno
	}
	return nil
}

// landlockCommand builds an *exec.Cmd that re-executes the current binary to
// apply Landlock filesystem confinement before execing the shell command.
// It is used as a fallback when /usr/bin/bwrap is unavailable.
func landlockCommand(ctx context.Context, opts ExecutionOptions) (*exec.Cmd, error) {
	if opts.Dir == "" {
		return nil, errors.New("sandbox workspace is required")
	}
	absDir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("resolve sandbox workspace: %w", err)
	}
	fd, err := unix.Open(absDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open sandbox workspace: %w", err)
	}
	workspace := os.NewFile(uintptr(fd), absDir)
	if err := checkWorkspace(ctx, workspace); err != nil {
		_ = workspace.Close()
		return nil, fmt.Errorf("unsafe sandbox workspace: %w", err)
	}
	_ = workspace.Close()

	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve executable for landlock helper: %w", err)
	}

	p := opts.Policy.Defaults()
	readOnly := "0"
	if p.Sandbox == "read-only" {
		readOnly = "1"
	}

	env := execenv.Filter(opts.Env)
	env = append(env,
		landlockExecEnv+"=1",
		landlockWorkspaceEnv+"="+absDir,
		landlockReadOnlyEnv+"="+readOnly,
		landlockCommandEnv+"="+opts.Command,
	)

	cmd := exec.Command(exe)
	cmd.Dir = absDir
	cmd.Env = env
	return cmd, nil
}
