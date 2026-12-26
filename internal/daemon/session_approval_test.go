package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

func TestSessionWorkerPermissionAllowAndDeny(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		t.Run(map[bool]string{true: "allow", false: "deny"}[allowed], func(t *testing.T) {
			ctrl := &permissionTestConn{id: "controller", messages: make(chan *protocol.JSONRPCMessage, 1)}
			w := NewSessionWorker(context.Background(), "s", "", nil, ctrl, nil)
			result := make(chan error, 1)
			go func() {
				ok, err := w.requestPermission(context.Background(), "bash", map[string]any{"command": "echo hi"})
				if ok != allowed && err == nil {
					result <- &agent.ToolDeniedError{Reason: "unexpected decision"}
					return
				}
				result <- err
			}()
			msg := <-ctrl.messages
			var req protocol.PermissionRequestNotification
			if err := json.Unmarshal(msg.Params, &req); err != nil {
				t.Fatal(err)
			}
			if err := w.RespondPermission(ctrl, req.RequestID, allowed); err != nil {
				t.Fatal(err)
			}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSessionWorkerPermissionLifecycle(t *testing.T) {
	w := NewSessionWorker(context.Background(), "s", "", nil, nil, nil)
	if _, err := w.requestPermission(context.Background(), "bash", nil); err == nil {
		t.Fatal("expected missing-controller denial")
	}
	ctrl := &permissionTestConn{id: "controller", messages: make(chan *protocol.JSONRPCMessage, 1)}
	observer := &permissionTestConn{id: "observer", messages: make(chan *protocol.JSONRPCMessage, 1)}
	if _, err := w.Attach(ctrl, 0, false); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { _, err := w.requestPermission(context.Background(), "bash", nil); result <- err }()
	req := <-ctrl.messages
	var p protocol.PermissionRequestNotification
	if err := json.Unmarshal(req.Params, &p); err != nil {
		t.Fatal(err)
	}
	if err := w.RespondPermission(observer, p.RequestID, true); err == nil {
		t.Fatal("accepted response from wrong controller")
	}
	w.Detach(ctrl)
	if err := <-result; err == nil {
		t.Fatal("detach did not resolve approval")
	}
	if err := w.RespondPermission(ctrl, p.RequestID, true); err == nil {
		t.Fatal("accepted stale replay")
	}
}

func TestSessionWorkerPermissionCancellation(t *testing.T) {
	ctrl := &permissionTestConn{id: "controller", messages: make(chan *protocol.JSONRPCMessage, 1)}
	w := NewSessionWorker(context.Background(), "s", "", nil, ctrl, nil)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := w.requestPermission(ctx, "bash", nil); result <- err }()
	<-ctrl.messages
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("expected cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("permission did not cancel")
	}
}

func TestOneShotEngineRequiresApproval(t *testing.T) {
	for _, mode := range []string{"allow", "deny", "cancel", "missing"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			runner := &approvalBashRunner{}
			reg := tools.NewRegistry(1000)
			reg.Register(tools.NewBashTool(dir, time.Second, tools.WithRunner(runner)))
			engine := agent.NewEngine(&childApprovalProvider{}, "test", 3, reg, memory.NewManager(dir), nil)
			var controller ClientConn
			ctrl := &permissionTestConn{id: "owner", messages: make(chan *protocol.JSONRPCMessage, 2)}
			if mode != "missing" {
				controller = ctrl
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			w := NewSessionWorker(ctx, "one-shot", "run", engine, controller, nil)
			done := make(chan error, 1)
			go func() { _, err := engine.Run(w.ctx, "run"); done <- err }()
			if controller != nil {
				select {
				case msg := <-ctrl.messages:
					var req protocol.PermissionRequestNotification
					if err := json.Unmarshal(msg.Params, &req); err != nil {
						t.Fatal(err)
					}
					if mode == "cancel" {
						w.Cancel()
					} else if err := w.RespondPermission(ctrl, req.RequestID, mode == "allow"); err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("no permission request")
				}
			}
			if err := <-done; err != nil && mode != "cancel" {
				t.Fatal(err)
			}
			if (len(runner.commands) == 1) != (mode == "allow") || len(runner.commands) > 1 {
				t.Fatalf("unexpected dispatches %v", runner.commands)
			}
		})
	}
}

type transferringController struct {
	*permissionTestConn
	transfer func()
}

func (c *transferringController) SendWithTimeout(msg *protocol.JSONRPCMessage, _ time.Duration) error {
	c.transfer()
	return c.Send(msg)
}

func TestSessionWorkerPermissionTransferDuringDelivery(t *testing.T) {
	first := &transferringController{permissionTestConn: &permissionTestConn{id: "first", messages: make(chan *protocol.JSONRPCMessage, 1)}}
	next := &permissionTestConn{id: "next", messages: make(chan *protocol.JSONRPCMessage, 1)}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	worker := NewSessionWorker(ctx, "s", "", nil, first, nil)
	first.transfer = func() {
		if _, err := worker.Attach(next, 0, true); err != nil {
			t.Fatal(err)
		}
	}
	allowed, err := worker.RequestPermission("bash", nil)
	var denied *agent.ToolDeniedError
	if allowed || !errors.As(err, &denied) {
		t.Fatalf("expected immediate denial on transfer, got %v, %v", allowed, err)
	}
	var req protocol.PermissionRequestNotification
	if err := json.Unmarshal((<-first.messages).Params, &req); err != nil {
		t.Fatal(err)
	}
	for _, controller := range []ClientConn{first, next} {
		if worker.RespondPermission(controller, req.RequestID, true) == nil {
			t.Fatal("stale approval accepted")
		}
	}
}
