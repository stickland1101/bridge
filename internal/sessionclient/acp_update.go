package sessionclient

import "encoding/json"

// AgentMessageChunk builds a newline-delimited ACP text notification.
func AgentMessageChunk(sessionID, text string) []byte {
	frame, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": "session/update",
		"params": map[string]any{
			"sessionId": sessionID,
			"update": map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]string{"type": "text", "text": text},
			},
		},
	})
	return append(frame, '\n')
}
