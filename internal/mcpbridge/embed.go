// Package mcpbridge carries the executor-side codeg-mcp WebSocket client.
//
// The client is embedded so `acp-remote` can install it on an ephemeral
// executor without a second download/artifact entry. See cmd/bridge/mcpbridge.go
// for the server side.
package mcpbridge

import _ "embed"

//go:embed client.py
var clientScript []byte

// ClientScript 返回可执行 Python 客户端源码。
func ClientScript() []byte { return clientScript }
