package deploy

import (
	"errors"
	"regexp"
)

type Plan struct {
	SHA, Tag, Digest, Rollback string
	TrafficGB, DiskPct         float64
}

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func Validate(p Plan) error {
	for _, pin := range []struct{ v, msg string }{{p.Digest, "digest pin sha256:64hex required"}, {p.Rollback, "rollback pin required"}} {
		if !digestRe.MatchString(pin.v) {
			return errors.New(pin.msg)
		}
	}
	if len(p.SHA) < 7 || p.Tag != p.SHA[:7] {
		return errors.New("tag must be bare sha[:7]")
	}
	if p.TrafficGB > 10 {
		return errors.New("traffic budget 10GB/day")
	}
	if p.DiskPct > 70 {
		return errors.New("disk budget df<=70%")
	}
	return nil
}
