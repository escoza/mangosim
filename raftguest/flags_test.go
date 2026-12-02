package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// getPutUsage matches main.go's -getput registration and captures its usage
// text: main registers the flags, and a test cannot call main.
var getPutUsage = regexp.MustCompile(`"getput", false, "((?:[^"\\]|\\.)*)"`)

// The -getput usage holds no internal plan or review code (X1 was one: any
// one or two capital letters and digits) and says what the flag restores (a
// GET) and what replaced it (POST).
func TestGetPutUsageInWords(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	m := getPutUsage.FindStringSubmatch(string(src))
	if m == nil {
		t.Fatal("no -getput registration with a literal usage text in main.go")
	}
	if code := regexp.MustCompile(`\b[A-Z]{1,2}[0-9]{1,2}\b`).FindString(m[1]); code != "" {
		t.Errorf("-getput usage %q holds the plan code %q", m[1], code)
	}
	for _, want := range []string{"as a GET", "before the default became POST"} {
		if !strings.Contains(m[1], want) {
			t.Errorf("-getput usage %q does not say %q", m[1], want)
		}
	}
}
