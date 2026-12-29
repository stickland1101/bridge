package mutationscore
func Score(killed,total int)float64{if total==0{return 1};return float64(killed)/float64(total)}
func Gate(score,threshold float64,survived int,enforce bool)bool{bad:=score<threshold||survived>0;return !(bad&&enforce)}
func Window(samples int,falseBlock bool)bool{return samples>=20&&!falseBlock}
