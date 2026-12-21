// Package credbroker implements the minimal cred-broker POC described in
// docs/cred-broker-internal-20261214.md (§4 capability token, §5.1 git relay,
// §2.4 audit):
//
//   - an opaque capability token (cbt_<32B base64url>) whose server-side
//     record only stores sha256(token), bound to
//     (trace, session, lane, backend, lease, repo, entry+ops+ref-pattern, exp);
//   - a git smart-HTTP relay that rejects anything outside that binding,
//     hard-denies direct pushes to refs/heads/{main,master,beta}, ref
//     deletion of protected refs or unmerged/out-of-namespace source refs,
//     and non-fast-forward (force) updates, while allowing create and
//     fast-forward update of refs the grant admits and deletion of a live
//     beta-merged fix/feat source branch once ancestry is proven;
//   - an append-only JSONL audit log that never contains a secret value, a
//     token plaintext or a request body.
//
// Secrets discipline (same rule as the design docs): no secret value is ever
// logged, persisted or echoed. The only derived values are the token's
// SHA-256 and its 12-hex display prefix. Upstream git credentials are read
// from an env var or a 0600 file per request and are written straight into
// the upstream Authorization header; they never enter an audit row, an error
// message or an HTTP response.
package credbroker
