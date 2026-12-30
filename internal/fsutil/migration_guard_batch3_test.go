package fsutil

import (
	"os"
	"strings"
	"testing"
)
// decouple-2 batch3 guard frozen. S1 happy delegate fsutil; S2 boundary perm literals 0600; S3 error no own Rename/CreateTemp; S4 wiring enroll.Store/placement/sched lease production files; S5 regression reintroduce hand-roll turns red.
func TestAtomicWriteMigrationGuardBatch3(t *testing.T){
 for _,c:=range []struct{path,perm string}{{"../enroll/store.go","0o600"},{"../placement/placement.go","0o600"},{"../sched/lease.go","0o600"}}{
  raw,err:=os.ReadFile(c.path); if err!=nil{t.Fatalf("%s: %v",c.path,err)}
  src:=string(raw)
  if !strings.Contains(src,"fsutil.WriteJSONAtomic")&&!strings.Contains(src,"fsutil.WriteFileAtomic"){t.Errorf("%s: does not delegate to fsutil",c.path)}
  if !strings.Contains(src,c.perm){t.Errorf("%s: perm %s missing",c.path,c.perm)}
  if strings.Contains(src,"os.Rename"){t.Errorf("%s: hand-rolls os.Rename",c.path)}
  if strings.Contains(src,"os.CreateTemp"){t.Errorf("%s: hand-rolls os.CreateTemp",c.path)}
 }
}
