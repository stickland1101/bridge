// Package a2aserver wires the official a2a-go v2 server stack into bridge.
//
// It implements the A2A 1.0 outer layer from
// a2a-bridge-cross-runtime-design-20261128 §3.2/§3.4/§5 P1:
//
//	control plane / execution host --A2A 1.0 (JSON-RPC + SSE)--> per-runtime a2a-go server
//	                                                          -> ACP host (stdio) -> coding agent
//
// The package owns four things:
//
//   - AgentCard generation, one card per (backend, runtime): Claude ≠ Pi ≠
//     OpenCode ≠ Codex, and ephemeral Colab runtimes are tagged
//     "colab-ephemeral". Public cards advertise only code-free skills; the
//     privileged skills are served by GetExtendedAgentCard. Cards can be
//     signed with a2acrypto.
//
//   - The A2A↔ACP mapping (design §3.2): contextId ↔ ACP session, Task ↔ one
//     ACP turn, INPUT_REQUIRED ↔ session/request_permission, SubscribeToTask /
//     GetTask reconnect. Terminal tasks are never restarted; a new user turn in
//     the same context is a new Task under the same contextId.
//
//   - A server assembly (NewServer) that mounts the JSON-RPC binding at the
//     runtime endpoint, the public card at /.well-known/agent-card.json, an
//     optional FileStore byte handler at /files/, and delegates to the SDK for
//     everything else. The SDK enforces A2A-Version: a missing header is read
//     as 0.3 and rejected with error -32009 (VERSION_NOT_SUPPORTED); we do not
//     silently serve 0.3.
//
//   - Transport bindings (Bindings): JSON-RPC is always served; gRPC is
//     opt-in via a listen address and served on a separate grpc.Server wired
//     to the same transport-agnostic RequestHandler; HTTP+JSON is opt-in via
//     a path prefix and mounted on the HTTP mux. BuildCard advertises exactly
//     the enabled set. Cards declare a bearer scheme, but this package does
//     not enforce it: authentication is the A2 work and is intentionally out
//     of scope here.
//
//   - A reconnection helper (WaitForTask / ResubscribeOrPoll) so a dropped SSE
//     stream is recovered by resubscribing or polling GetTask, never by failing
//     the task.
//
// Boundary with the artifact-sync package (internal/a2a): this package takes
// the official a2asrv/taskstore.Store interface directly (artifact-sync's
// FileTaskStore is passed as-is), and defines the narrow ArtifactFileStore
// interface that artifact-sync's FileStore satisfies (VerifyURL + Open). The
// FileStore HTTP handler the artifact-sync report left unwired is mounted
// here, and AdaptSnapshotter bridges the two packages' SnapshotReason types
// (identical string values, distinct named types). Nothing else in this
// package imports internal/a2a.
//
// The ACP host itself (spawning claude-agent-acp / pi-acp / opencode / codex
// and speaking Zed ACP over stdio) is deliberately outside this package: the
// executor depends on the narrow ACPRunner seam, which the per-runtime host
// implements. Tests use an in-memory fake and never contact Colab.
package a2aserver
