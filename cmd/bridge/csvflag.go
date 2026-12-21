package main

import (
	"strings"
)

// csvFlag accepts a repeatable flag whose values may also be comma-separated.
type csvFlag []string

func (f *csvFlag) String() string {
	if f == nil {
		return ""
	}
	return strings.Join(*f, ",")
}

func (f *csvFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*f = append(*f, part)
		}
	}
	return nil
}
