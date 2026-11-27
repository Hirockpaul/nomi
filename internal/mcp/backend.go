package mcp

import (
	"context"

	"github.com/Hirockpaul/nomi/internal/agent"
	"github.com/Hirockpaul/nomi/internal/client"
	"github.com/Hirockpaul/nomi/internal/guest"
)

// ClientBackend binds a daemon client to one agent.
type ClientBackend struct {
	C     *client.Client
	Agent string
}

func (b ClientBackend) Exec(ctx context.Context, r guest.ExecRequest) (guest.ExecResponse, error) {
	return b.C.Exec(ctx, b.Agent, r)
}
func (b ClientBackend) ReadFile(ctx context.Context, r guest.FileReadRequest) (guest.FileReadResponse, error) {
	return b.C.ReadFile(ctx, b.Agent, r)
}
func (b ClientBackend) WriteFile(ctx context.Context, r guest.FileWriteRequest) (guest.FileWriteResponse, error) {
	return b.C.WriteFile(ctx, b.Agent, r)
}
func (b ClientBackend) ListFiles(ctx context.Context, r guest.FileListRequest) (guest.FileListResponse, error) {
	return b.C.ListFiles(ctx, b.Agent, r)
}
func (b ClientBackend) Browser(ctx context.Context, r guest.BrowserRequest) (guest.BrowserResponse, error) {
	return b.C.Browser(ctx, b.Agent, r)
}
func (b ClientBackend) Screenshot(ctx context.Context) ([]byte, error) {
	return b.C.Screenshot(ctx, b.Agent)
}
func (b ClientBackend) Checkpoint(ctx context.Context, name, note string) (agent.Checkpoint, error) {
	return b.C.Checkpoint(ctx, b.Agent, name, note)
}
func (b ClientBackend) ListCheckpoints(ctx context.Context) ([]agent.Checkpoint, error) {
	return b.C.ListCheckpoints(ctx, b.Agent)
}
func (b ClientBackend) Rollback(ctx context.Context, id string) (agent.RollbackResult, error) {
	return b.C.Rollback(ctx, b.Agent, id, false)
}
