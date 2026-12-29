package frame
import ("encoding/binary";"errors";"hash/crc32")
var ErrFrame=errors.New("frame")
func Encode(p []byte)[]byte{out:=make([]byte,0,len(p)+11);out=append(out,'B','F',1);var b[4]byte;binary.BigEndian.PutUint32(b[:],uint32(len(p)));out=append(out,b[:]...);out=append(out,p...);binary.BigEndian.PutUint32(b[:],crc32.ChecksumIEEE(p));return append(out,b[:]...)}
func Decode(in []byte)([]byte,error){if len(in)<11||in[0]!='B'||in[1]!='F'||in[2]!=1{return nil,ErrFrame};n:=binary.BigEndian.Uint32(in[3:7]);if uint32(len(in))!=11+n{return nil,ErrFrame};p:=in[7:7+n];if crc32.ChecksumIEEE(p)!=binary.BigEndian.Uint32(in[7+n:]){return nil,ErrFrame};return append([]byte(nil),p...),nil}
