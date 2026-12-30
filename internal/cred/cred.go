package cred

import (
	"strings"
	"time"
)

type Capability struct {
	Ref     string
	Scopes  []string
	Expires time.Time
}

func Authorize(c Capability, s string, now time.Time) bool {
	if !strings.HasPrefix(c.Ref, "cred://") || !now.Before(c.Expires) {
		return false
	}
	for _, x := range c.Scopes {
		if x == s {
			return true
		}
	}
	return false
}
