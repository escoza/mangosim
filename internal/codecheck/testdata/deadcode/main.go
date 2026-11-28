// Command deadcode is the fixture of deadcode_test.go: its main reaches
// deadlib.Live and nothing else.
package main

import "example.invalid/codecheck/deadcode/deadlib"

func main() {
	_ = deadlib.Live()
}
