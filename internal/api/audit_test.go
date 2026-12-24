package api

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/giantswarm/mcp-oauth/providers"
	"github.com/stretchr/testify/require"
)

// The audit record of a tool call names the validated caller by issuer and
// subject, never by email.
func TestToolCallAuditNamesTheCallerWithoutTheirEmail(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	ctx := handler.ContextWithUserInfo(t.Context(), &providers.UserInfo{ID: "jane", Issuer: "https://dex.example", Email: "jane@example.com", EmailVerified: true})
	NewMCPServer(newCatalog(), "test", nil).HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_skill_sources"}}`))

	require.Contains(t, logs.String(), `"tool":"list_skill_sources"`)
	require.Contains(t, logs.String(), `"subject":"jane"`)
	require.Contains(t, logs.String(), `"issuer":"https://dex.example"`)
	require.NotContains(t, logs.String(), "jane@example.com")
}
