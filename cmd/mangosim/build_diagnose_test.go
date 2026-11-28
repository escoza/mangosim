package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `mangosim build` without -o diagnoses with real overlay directories: the
// diagnosis reads each package's source from disk for its os/exec and UDP
// warnings, and a module that the build list replaces by absolute path would
// otherwise get a virtual directory (compat.PrepareGuest), which is not on
// disk, and the warnings would silently disappear.
func TestBuildDiagnoseWarnsForAbsoluteReplace(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the go command")
	}
	modcache, err := os.MkdirTemp("", "mangosim-modcache")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(modcache) })
	t.Setenv("GOMODCACHE", modcache)
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	const dep = "example.com/dep"
	root := t.TempDir()
	depDir, mainDir := filepath.Join(root, "dep"), filepath.Join(root, "m")
	write := func(dir string, files map[string]string) {
		for name, body := range files {
			p := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(depDir, map[string]string{
		"go.mod": "module " + dep + "\n\ngo 1.24\n",
		"dep.go": "package dep\n\nimport (\n\t\"net\"\n\t\"os/exec\"\n)\n\n" +
			"func Run() error { return exec.Command(\"true\").Run() }\n\n" +
			"func Listen() (net.Conn, error) {\n\tif _, err := net.ListenUDP(\"udp\", nil); err != nil {\n\t\treturn nil, err\n\t}\n\treturn net.DialUDP(\"udp\", nil, nil)\n}\n",
	})
	write(mainDir, map[string]string{
		"go.mod":  "module absprobe\n\ngo 1.24\n\nrequire " + dep + " v0.0.0\n\nreplace " + dep + " => " + depDir + "\n",
		"main.go": "package main\n\nimport \"" + dep + "\"\n\nfunc main() { dep.Run(); dep.Listen() }\n",
	})
	t.Chdir(mainDir)
	rc, so, se := runBuild(t, "./...")
	if rc != 0 {
		t.Fatalf("rc=%d\n%s%s", rc, so, se)
	}
	for _, want := range []string{"[exec] ", "[udp] ", dep, "warnings"} {
		if !strings.Contains(so, want) {
			t.Errorf("the diagnosis misses %q (the scan skipped the replaced module?):\n%s", want, so)
		}
	}
	if strings.Contains(so, "cannot be read") {
		t.Errorf("the scan could not read a package directory:\n%s", so)
	}
}
