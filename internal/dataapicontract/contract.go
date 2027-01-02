// Package dataapicontract is the keeper-side validator for the
// contracts/data-api single-truth contract; broker golden snapshots in
// contracts/data-api/golden.json must match Validate on shared fixtures.
package dataapicontract

type Grant struct {
	Owner string   `json:"owner"`
	Kinds []string `json:"kinds"`
	Ops   []string `json:"ops"`
}

type Case struct {
	Name           string           `json:"name"`
	Owner          string           `json:"owner"`
	Kind           string           `json:"kind"`
	Op             string           `json:"op"`
	IdempotencyKey string           `json:"idempotency_key"`
	Items          []map[string]any `json:"items"`
	Grant          Grant            `json:"grant"`
	AuditUp        bool             `json:"audit_up"`
	Surface        string           `json:"surface"`
	SeenKeys       []string         `json:"seen_keys"`
}

type Result struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Applied int    `json:"applied"`
}

func reject(status int, code string) Result { return Result{status, code, 0} }

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// Validate applies contract rules in fail-closed order: admin surface
// hides data plane, audit down rejects, ownership/kind grant checks,
// redaction, idempotent replay, empty batch.
func Validate(c Case) Result {
	if c.Surface == "admin" {
		return reject(404, "admin_404")
	}
	if !c.AuditUp {
		return reject(503, "audit_down")
	}
	if c.Owner != c.Grant.Owner {
		return reject(403, "idor")
	}
	if !contains(c.Grant.Kinds, c.Kind) || !contains(c.Grant.Ops, c.Op) {
		return reject(403, "kind_confusion")
	}
	for _, it := range c.Items {
		for k := range it {
			if k == "secret" || k == "token" || k == "password" {
				return reject(422, "redact_hit")
			}
		}
	}
	if contains(c.SeenKeys, c.IdempotencyKey) {
		return Result{200, "idempotent_replay", 0}
	}
	if len(c.Items) == 0 {
		return reject(400, "empty_batch")
	}
	return Result{200, "ok", len(c.Items)}
}
