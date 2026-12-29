package mutationscore
import "testing"
func TestGateWindow(t *testing.T){if Score(1,2)!=0.5||Gate(0,0.8,1,false)!=true||Gate(0,0.8,1,true)!=false||!Window(20,false)||Window(20,true){t.Fatal()}}
