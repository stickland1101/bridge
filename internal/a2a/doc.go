// Package a2a implements the file-synchronisation units that bridge uses on
// top of the A2A protocol.
//
// The design is documented in a2a-bridge-cross-runtime-design-20261128.md
// §3.3 and a2a-protocol-bridge-compat-20261128 §6.3. The invariants are:
//
//   - One logical file is one Artifact. Its metadata carries logicalPath
//     (repository-relative, never an absolute host path), sha256, size,
//     mtime, backend and taskId. Absolute paths are rejected, not rewritten.
//   - Small files (< DefaultInlineThreshold) travel inline as an A2A raw/
//     file-with-bytes part. Large files travel as a URL part pointing at a
//     short-lived signed FileStore URL; bytes never go through JSON-RPC.
//   - Streaming uses TaskArtifactUpdateEvent append/lastChunk chunks. The
//     receiver reassembles into a temporary file, verifies sha256 and size,
//     and only then renames it into place. A corrupt chunk is rejected before
//     any destination byte is committed.
//   - The final artifact of a snapshot is a DataPart manifest
//     {"manifest":[{logicalPath,sha256,size}]}. A new runtime calls
//     MissingEntries to fetch only files whose content hash is absent locally.
//   - FileStore (content-addressed bytes) and TaskStore (A2A task JSON) are
//     separate concerns. TaskStore is the pluggable a2asrv/taskstore.Store
//     interface; FileTaskStore is the control-plane durable implementation and
//     the SDK's InMemory store is used only as a test double.
//   - Snapshots happen at three points: INPUT_REQUIRED, task completion and
//     periodically for long tasks. Snapshotter/SnapshotReason express the hook;
//     the ACP main loop is responsible for calling it (this package does not
//     modify cmd/acp-remote). WorkspaceSnapshotter is the reference
//     implementation: it walks the resolved workspace, stores every file and the
//     manifest object in the FileStore, and writes an idempotent index record
//     keyed by (taskID, reason).
package a2a
