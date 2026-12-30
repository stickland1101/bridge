package credbroker

import (
	"os"
	"path/filepath"
	"testing"
)

// Second Go lander retired: Actions + auto_merge is the only lander.
// Given the repo tree, When checked, Then trunk lander paths must be absent.
func TestSecondGoLanderRetired(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, p := range []string{
		"internal/trunk",
		"cmd/bridge/trunk.go",
		"cmd/bridge/trunk_land.go",
		"cmd/bridge/trunk_land_test.go",
		"internal/credbroker/land_admin.go",
		"internal/credbroker/land_admin_test.go",
		"internal/credbroker/land_push.go",
		"internal/credbroker/land_push_test.go",
	} {
		if _, err := os.Stat(filepath.Join(root, p)); !os.IsNotExist(err) {
			t.Errorf("retired lander path still present: %s (err=%v)", p, err)
		}
	}
}
