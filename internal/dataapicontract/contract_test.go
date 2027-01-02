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
