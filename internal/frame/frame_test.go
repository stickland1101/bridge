package frame
import "testing"
func TestRoundTripTruncateVersion(t *testing.T){e:=Encode([]byte("hi"));d,err:=Decode(e);if err!=nil||string(d)!="hi"{t.Fatal(d,err)};for i:=0;i<len(e);i++{if _,err:=Decode(e[:i]);err==nil{t.Fatal("truncate",i)}};e[2]=2;if _,err:=Decode(e);err==nil{t.Fatal("version")}}
func FuzzDecode(f *testing.F){f.Add(Encode([]byte("x")));f.Fuzz(func(t *testing.T,in []byte){_,_ = Decode(in)})}
