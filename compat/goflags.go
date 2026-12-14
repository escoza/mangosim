package compat

import (
	"strings"

	"go.escoza.com/mangosim/internal/goflags"
)

// buildTags is the -tags value tags as go/build's BuildTags list, read as the
// go command's tagsFlag reads it: a value with a space or a single quote is
// split as GOFLAGS is (quoted fields, the quotes removed) and not at commas
// ("-tags 'a b'" is go 1.12's spelling); any other value is split at commas.
// Empty names are dropped.
func buildTags(tags string) []string {
	var names []string
	if strings.ContainsAny(tags, " '") {
		for _, f := range goflags.Fields(tags) {
			if f = goflags.Field(f); f != "" {
				names = append(names, f)
			}
		}
		return names
	}
	for _, t := range strings.Split(tags, ",") {
		if t != "" {
			names = append(names, t)
		}
	}
	return names
}
