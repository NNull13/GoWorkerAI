package app

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// TryTool connects a tool that need not be published and lists what it offers.
func (b *ClientBackend) TryTool(ctx context.Context, req client.TryToolRequest) (client.ToolTrial, error) {
	trial, err := b.api.TryTool(ctx, req)
	return trial, b.mapError(err)
}

// SetSecret keeps the key of a tool in the daemon.
func (b *ClientBackend) SetSecret(ctx context.Context, name, value string) error {
	_, err := b.api.SetSecret(ctx, name, value)
	return b.mapError(err)
}
