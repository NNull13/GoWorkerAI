package app

import (
	"context"
	"encoding/json"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// TryTool connects a tool that need not be published and lists what it offers.
func (b *ClientBackend) TryTool(ctx context.Context, req client.TryToolRequest) (client.ToolTrial, error) {
	trial, err := b.api.TryTool(ctx, req)
	return trial, b.mapError(err)
}

// Secrets names the keys that the daemon keeps.
func (b *ClientBackend) Secrets(ctx context.Context) (client.SecretList, error) {
	return b.api.Secrets(ctx)
}

// SetSecret keeps the key of a tool in the daemon.
func (b *ClientBackend) SetSecret(ctx context.Context, name, value string) error {
	_, err := b.api.SetSecret(ctx, name, value)
	return b.mapError(err)
}

// Functions lists the tools made of code, with their drafts.
func (b *ClientBackend) Functions(ctx context.Context) (client.FunctionList, error) {
	list, err := b.api.Functions(ctx)
	return list, b.mapError(err)
}

// SaveFunction keeps a draft.
func (b *ClientBackend) SaveFunction(ctx context.Context, name string, draft client.FunctionDraft) (client.Function, error) {
	f, err := b.api.SaveFunction(ctx, name, draft)
	return f, b.mapError(err)
}

// DiscardFunction deletes a draft.
func (b *ClientBackend) DiscardFunction(ctx context.Context, name string) error {
	_, err := b.api.DiscardFunction(ctx, name)
	return b.mapError(err)
}

// CheckFunction compiles a function and runs its examples.
func (b *ClientBackend) CheckFunction(ctx context.Context, name string) (client.FunctionCheck, error) {
	check, err := b.api.CheckFunction(ctx, name)
	return check, b.mapError(err)
}

// TryFunction runs a function once for real.
func (b *ClientBackend) TryFunction(ctx context.Context, name string, input json.RawMessage) (client.FunctionOutcome, error) {
	outcome, err := b.api.TryFunction(ctx, name, input)
	return outcome, b.mapError(err)
}

// PublishFunction turns a draft on.
func (b *ClientBackend) PublishFunction(ctx context.Context, name string, confirm bool) (client.Revision, error) {
	revision, err := b.api.PublishFunction(ctx, name, confirm)
	return revision, b.mapError(err)
}

// InstallLanguage downloads a language for the daemon alone.
func (b *ClientBackend) InstallLanguage(ctx context.Context, name string) error {
	_, err := b.api.InstallLanguage(ctx, name)
	return b.mapError(err)
}
