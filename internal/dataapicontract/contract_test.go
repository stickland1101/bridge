package dataapicontract

import (
	"encoding/json"
	"os"
	"testing"
)

func TestContractFixturesMatchGolden(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/data-api/fixtures.json")
	if err != nil { t.Fatal(err) }
	var cases []Case
	if err := json.Unmarshal(raw, &cases); err != nil { t.Fatal(err) }
	graw, err := os.ReadFile("../../contracts/data-api/golden.json")
	if err != nil { t.Fatal(err) }
	var golden map[string]Result
	if err := json.Unmarshal(graw, &golden); err != nil { t.Fatal(err) }
	if len(cases) != len(golden) { t.Fatalf("cases %d golden %d", len(cases), len(golden)) }
	for _, c := range cases {
		got := Validate(c)
		want := golden[c.Name]
		if got != want { t.Errorf("%s got %+v want %+v", c.Name, got, want) }
	}
}

func TestValidateNegativeVariants(t *testing.T) {
	base := Case{Name: "x", Owner: "o1", Kind: "task", Op: "append", IdempotencyKey: "k",
		Items: []map[string]any{{"id": "t"}}, Grant: Grant{Owner: "o1", Kinds: []string{"task"}, Ops: []string{"append"}},
		AuditUp: true, Surface: "data"}
	for _, key := range []string{"secret", "token", "password"} {
		c := base
		c.Items = []map[string]any{{key: "REDACT_ME"}}
		if got := Validate(c); got.Code != "redact_hit" || got.Status != 422 {
			t.Errorf("%s got %+v", key, got)
		}
	}
	c := base
	c.Op = "read"
	if got := Validate(c); got.Code != "kind_confusion" {
		t.Errorf("op confusion got %+v", got)
	}
	c = base
	c.Items = []map[string]any{{"id": "a"}, {"id": "b"}}
	if got := Validate(c); got.Applied != 2 || got.Code != "ok" {
		t.Errorf("multi got %+v", got)
	}
}
