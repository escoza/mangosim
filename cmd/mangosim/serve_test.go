package main

import (
	"bufio"
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// testHost is the listen address the handler tests give reportHandler.
const testHost = "127.0.0.1:8377"

// serveFixture is a whole bundle (with a time zone database when zone) and
// the bundle loadBundle reads from it.
func serveFixture(t *testing.T, zone bool) (string, *bundle) {
	t.Helper()
	var z []byte
	if zone {
		z = []byte("PK zone database")
	}
	dir, _ := synthBundle(t, synthHeader(), []byte("line one\nline two\n"), z)
	b, err := loadBundle(dir, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	return dir, b
}

// serveReq is h's answer to method path with Host host.
func serveReq(h http.Handler, method, path, host string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://"+testHost+path, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// wantRoute is what one route must answer, computed from the viewer
// functions and the bundle's files, not from reportRoutes.
func wantRoute(t *testing.T, dir string, b *bundle, name string) (ctype string, body []byte) {
	t.Helper()
	var w bytes.Buffer
	var err error
	switch name {
	case "index.html":
		ctype, err = "text/html; charset=utf-8", viewer.RenderReport(&w, b.doc, b.trace)
		body = w.Bytes()
	case "client.html":
		ctype, err = "text/html; charset=utf-8", viewer.RenderReportShell(&w, b.doc.Format)
		body = w.Bytes()
	case "report.js":
		ctype = "text/javascript; charset=utf-8"
		body, err = viewer.ReportAsset(name)
	case "report.css":
		ctype = "text/css; charset=utf-8"
		body, err = viewer.ReportAsset(name)
	default:
		ctype = map[string]string{"run.json": "application/json", "trace.txt": "text/plain; charset=utf-8", "test.wasm": "application/wasm", "zoneinfo": "application/octet-stream"}[name]
		if ctype == "" {
			t.Fatalf("route %s: no expected answer in the test", name)
		}
		body, err = os.ReadFile(filepath.Join(dir, name))
	}
	if err != nil {
		t.Fatal(err)
	}
	return ctype, body
}

// metaPolicyRE is a page's policy meta element.
var metaPolicyRE = regexp.MustCompile(`<meta http-equiv="Content-Security-Policy" content="([^"]+)">`)

// TestServeRoutes: serve answers from one table. Per route: status, content
// type, body equal to the viewer function's output or the bundle's file, the
// pages' policy header equal to their meta, the common headers, HEAD. POST and
// the other methods are 405, an unknown path is 404. Every viewer.ReportLinks
// name is a route and every route is referenced or a bundle file; serve.go
// names no other way to answer (by the parsed source).
func TestServeRoutes(t *testing.T) {
	dir, b := serveFixture(t, true)
	h := reportHandler(os.DirFS(dir), b, testHost)
	for _, r := range reportRoutes {
		t.Run(r.name, func(t *testing.T) {
			ctype, body := wantRoute(t, dir, b, r.name)
			paths := []string{"/" + r.name}
			if r.name == "index.html" {
				paths = append(paths, "/")
			}
			for _, path := range paths {
				rec := serveReq(h, http.MethodGet, path, testHost)
				if rec.Code != 200 || rec.Header().Get("Content-Type") != ctype || !bytes.Equal(rec.Body.Bytes(), body) {
					t.Fatalf("GET %s: %d %q, body equal %v; want 200 %q and the body", path, rec.Code, rec.Header().Get("Content-Type"), bytes.Equal(rec.Body.Bytes(), body), ctype)
				}
				hd := rec.Header()
				if hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Cache-Control") != "no-store" || hd.Get("Last-Modified") != "" {
					t.Errorf("GET %s: headers %v", path, hd)
				}
				csp := hd.Get("Content-Security-Policy")
				if strings.HasPrefix(ctype, "text/html") {
					m := metaPolicyRE.FindSubmatch(body)
					if m == nil || csp != string(m[1]) {
						t.Errorf("GET %s: policy header %q, meta %q", path, csp, m)
					}
				} else if csp != "" {
					t.Errorf("GET %s: a policy header on a file: %q", path, csp)
				}
			}
			head := serveReq(h, http.MethodHead, "/"+r.name, testHost)
			if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(len(body)) {
				t.Errorf("HEAD: %d, body %d bytes, length %q", head.Code, head.Body.Len(), head.Header().Get("Content-Length"))
			}
			for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions, "BREW"} {
				rec := serveReq(h, m, "/"+r.name, testHost)
				if rec.Code != http.StatusMethodNotAllowed || bytes.Contains(rec.Body.Bytes(), body) || rec.Header().Get("Allow") != "GET, HEAD" {
					t.Errorf("%s: %d, Allow %q; want 405", m, rec.Code, rec.Header().Get("Allow"))
				}
			}
		})
	}
	if rec := serveReq(h, http.MethodGet, "/index.html", testHost); bytes.Contains(rec.Body.Bytes(), []byte("<script")) {
		t.Error("the server page holds a script")
	}
	for _, p := range []string{"/nope", "/index.htm", "/run.json/", "//run.json", "/../run.json", "/./run.json", "/RUN.JSON", "/viewer.go", "/report.go"} {
		if rec := serveReq(h, http.MethodGet, p, testHost); rec.Code != 404 {
			t.Errorf("GET %s: %d, want 404", p, rec.Code)
		}
	}
	// A run that mounted no time zone database has no zoneinfo route.
	dir2, b2 := serveFixture(t, false)
	if rec := serveReq(reportHandler(os.DirFS(dir2), b2, testHost), http.MethodGet, "/zoneinfo", testHost); rec.Code != 404 {
		t.Errorf("zoneinfo of a bundle without one: %d, want 404", rec.Code)
	}
	// A file edited after the load is an error, not an answer.
	if err := os.WriteFile(filepath.Join(dir, "test.wasm"), []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := serveReq(h, http.MethodGet, "/test.wasm", testHost); rec.Code != 500 {
		t.Errorf("test.wasm edited after load: %d, want 500", rec.Code)
	}
	routes := map[string]bool{}
	for _, r := range reportRoutes {
		routes[r.name] = true
	}
	for _, l := range viewer.ReportLinks {
		if !routes[l] {
			t.Errorf("the pages reference %s, which is no route", l)
		}
	}
	for _, r := range reportRoutes {
		isFile := slices.ContainsFunc(bundleFiles, func(f bundleFile) bool { return f.name == r.name })
		if !isFile && !slices.Contains(viewer.ReportLinks, r.name) {
			t.Errorf("route %s is neither referenced by the pages nor a bundle file", r.name)
		}
	}
	src, err := os.ReadFile(filepath.Join(testWd, "serve.go"))
	if err != nil {
		t.Fatal(err)
	}
	if p := serveHTTPUses(t, string(src)); len(p) != 0 {
		t.Errorf("serve.go uses net/http beyond the handler of reportRoutes: %q", p)
	}
	if p := serveHTTPUses(t, "package p\nvar _ = http.FileServer\nvar _ = http.HandleFunc\nvar _ = http.Error\n"); len(p) != 2 {
		t.Errorf("planted source: %q, want FileServer and HandleFunc", p)
	}
}

// serveHTTPAllowed is every net/http name serve.go may use: one handler over
// reportRoutes and the server that runs it. A mux, a file server, ServeFile
// or ServeContent would answer paths or set headers outside the table.
var serveHTTPAllowed = map[string]bool{
	"Handler": true, "HandlerFunc": true, "ResponseWriter": true, "Request": true, "MethodGet": true, "MethodHead": true,
	"Error": true, "NotFound": true, "StatusMisdirectedRequest": true, "StatusMethodNotAllowed": true,
	"StatusInternalServerError": true, "Server": true, "ErrServerClosed": true,
}

// serveHTTPUses lists the http.<Name> selectors of src not in serveHTTPAllowed.
func serveHTTPUses(t *testing.T, src string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "serve.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "http" && !serveHTTPAllowed[sel.Sel.Name] {
				out = append(out, sel.Sel.Name)
			}
		}
		return true
	})
	return out
}

// TestServeHostRefused: a request whose Host is not the listen address is
// refused with nothing of the bundle in the answer, for every method (the
// Host check comes before the method check, so a foreign POST is 421, not
// 405) on every route and an unknown path, through the handler and through
// the running server.
func TestServeHostRefused(t *testing.T) {
	dir, b := serveFixture(t, true)
	h := reportHandler(os.DirFS(dir), b, testHost)
	paths := []string{"/", "/nope"}
	for _, r := range reportRoutes {
		paths = append(paths, "/"+r.name)
	}
	for _, host := range []string{"127.0.0.1:8378", "localhost:8377", "127.0.0.1", "", "evil.example:8377", "127.0.0.1:8377.evil.example", "[::1]:8377"} {
		for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions, "BREW"} {
			for _, path := range paths {
				rec := serveReq(h, m, path, host)
				if rec.Code != http.StatusMisdirectedRequest || rec.Header().Get("Content-Type") == "application/wasm" || bytes.Contains(rec.Body.Bytes(), []byte("TestDistinct")) {
					t.Errorf("Host %q %s %s: %d, want 421 and no bundle data", host, m, path, rec.Code)
				}
			}
		}
	}
	addr, stop := startServe(t, dir)
	defer stop()
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "attacker.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("running server, Host attacker.example: %d, want 421", resp.StatusCode)
	}
}

// startServe runs `serve DIR` until stop and returns its printed address.
func startServe(t *testing.T, dir string, extra ...string) (string, func() int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	pr, pw := io.Pipe()
	var se bytes.Buffer
	done := make(chan int, 1)
	go func() {
		rc := serveRun(ctx, append(extra, dir), pw, &se)
		pw.Close()
		done <- rc
	}()
	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		cancel()
		t.Fatalf("serve printed %q: %v; stderr %q, rc %d", line, err, se.String(), <-done)
	}
	go io.Copy(io.Discard, pr)
	m := regexp.MustCompile(`at http://([^/ ]+)/`).FindStringSubmatch(line)
	if m == nil {
		cancel()
		t.Fatalf("serve printed %q, no address", line)
	}
	return m[1], func() int { cancel(); return <-done }
}

// TestServeLoopbackOnly: an -addr whose host is not a loopback IP literal is
// exit 2 before listening (no address printed, even with the run already
// stopped); loopback forms are accepted and serve the page.
func TestServeLoopbackOnly(t *testing.T) {
	dir, b := serveFixture(t, false)
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	for _, addr := range []string{"0.0.0.0:0", ":0", "[::]:0", "localhost:0", "192.0.2.1:0", "203.0.113.9:0", "example.com:0", "127.0.0.1", "[::1%lo]:0", "", "[::ffff:0.0.0.0]:0"} {
		if err := loopbackAddr(addr); err == nil {
			t.Errorf("loopbackAddr(%q) accepted", addr)
		}
		var so, se bytes.Buffer
		if rc := serveRun(stopped, []string{"-addr", addr, dir}, &so, &se); rc != 2 || so.Len() != 0 || !strings.Contains(se.String(), "-addr") {
			t.Errorf("-addr %q: exit %d, stdout %q, stderr %q; want 2 before listening", addr, rc, so.String(), se.String())
		}
	}
	for _, addr := range []string{"127.0.0.1:0", "127.0.0.2:0", "[::1]:0", "[::ffff:127.0.0.1]:0"} {
		if err := loopbackAddr(addr); err != nil {
			t.Errorf("loopbackAddr(%q): %v", addr, err)
		}
	}
	for _, addr := range []string{"127.0.0.1:0", "[::1]:0"} {
		if addr == "[::1]:0" {
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				t.Logf("no IPv6 loopback here: %v", err)
				continue
			}
			ln.Close()
		}
		got, stop := startServe(t, dir, "-addr", addr)
		resp, err := http.Get("http://" + got + "/")
		if err != nil {
			stop()
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		_, want := wantRoute(t, dir, b, "index.html")
		if resp.StatusCode != 200 || !bytes.Equal(body, want) {
			t.Errorf("-addr %s: GET / %d, body equal %v", addr, resp.StatusCode, bytes.Equal(body, want))
		}
		if rc := stop(); rc != 0 {
			t.Errorf("-addr %s: exit %d after stop, want 0", addr, rc)
		}
	}
}

// ip6 is the IPv6 address with these leading bytes and last byte last.
func ip6(last byte, lead ...byte) net.IP {
	ip := make(net.IP, net.IPv6len)
	copy(ip, lead)
	ip[15] = last
	return ip
}

// TestServeLoopbackClasses: -addr accepts an address exactly when it is
// loopback, over every net.IP class. The addresses are built from bytes, not
// written as literals. One v4 and one v6 representative per class predicate
// (each checked to be in its class) is refused through loopbackAddr and
// through serve; then every IPv4 /16 and every leading two bytes of IPv6 is
// accepted exactly when net.IP.IsLoopback holds.
func TestServeLoopbackClasses(t *testing.T) {
	dir, _ := serveFixture(t, false)
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	classes := []struct {
		name string
		is   func(net.IP) bool
		ips  []net.IP
	}{
		{"private", net.IP.IsPrivate, []net.IP{net.IPv4(10, 0, 0, 1), net.IPv4(172, 16, 0, 1), net.IPv4(192, 168, 1, 1), ip6(1, 0xfd), ip6(1, 0xfc)}},
		{"link-local unicast", net.IP.IsLinkLocalUnicast, []net.IP{net.IPv4(169, 254, 1, 1), ip6(1, 0xfe, 0x80)}},
		{"global unicast", net.IP.IsGlobalUnicast, []net.IP{net.IPv4(192, 0, 2, 1), net.IPv4(198, 51, 100, 1), ip6(1, 0x20, 0x01, 0x0d, 0xb8)}},
		{"unspecified", net.IP.IsUnspecified, []net.IP{net.IPv4zero, net.IPv6unspecified}},
		{"multicast", net.IP.IsMulticast, []net.IP{net.IPv4(239, 1, 2, 3), ip6(1, 0xff, 0x0e)}},
		{"link-local multicast", net.IP.IsLinkLocalMulticast, []net.IP{net.IPv4(224, 0, 0, 1), ip6(1, 0xff, 0x02)}},
		{"interface-local multicast", net.IP.IsInterfaceLocalMulticast, []net.IP{ip6(1, 0xff, 0x01)}},
	}
	for _, c := range classes {
		for _, ip := range c.ips {
			addr := net.JoinHostPort(ip.String(), "0")
			if !c.is(ip) || ip.IsLoopback() {
				t.Fatalf("%s: %s is not in its class, or is loopback", c.name, addr)
			}
			if err := loopbackAddr(addr); err == nil {
				t.Errorf("%s: loopbackAddr(%q) accepted", c.name, addr)
			}
			var so, se bytes.Buffer
			if rc := serveRun(stopped, []string{"-addr", addr, dir}, &so, &se); rc != 2 || so.Len() != 0 || !strings.Contains(se.String(), "loopback only") {
				t.Errorf("%s: -addr %q: exit %d, stdout %q, stderr %q; want 2 before listening", c.name, addr, rc, so.String(), se.String())
			}
		}
	}
	accepted := 0
	for hi := 0; hi < 256; hi++ {
		for lo := 0; lo < 256; lo++ {
			for _, ip := range []net.IP{net.IPv4(byte(hi), byte(lo), 2, 3), ip6(1, byte(hi), byte(lo))} {
				addr := net.JoinHostPort(ip.String(), "0")
				if err := loopbackAddr(addr); (err == nil) != ip.IsLoopback() {
					t.Fatalf("loopbackAddr(%q): %v; loopback %v", addr, err, ip.IsLoopback())
				} else if err == nil {
					accepted++
				}
			}
		}
	}
	if accepted != 257 { // the 256 /16s of 127/8, and the IPv6 loopback, whose leading bytes are 0
		t.Errorf("accepted %d addresses, want 257: the /16s of 127/8 and the IPv6 loopback", accepted)
	}
}

// dirNames is the sorted names in dir.
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// TestExportDirMode: a new OUT gets 0o755 less the umask, as os.Mkdir gives
// (ref, made beside it, is the umask's answer), never os.MkdirTemp's 0o700;
// an existing empty OUT keeps its own mode (0o750, set with chmod, which no
// umask touches). The umask is read from ref, never set: it is process-wide.
func TestExportDirMode(t *testing.T) {
	dir, _ := serveFixture(t, false)
	parent := t.TempDir()
	ref := filepath.Join(parent, "ref")
	if err := os.Mkdir(ref, 0o777); err != nil {
		t.Fatal(err)
	}
	perm := func(p string) os.FileMode {
		t.Helper()
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	want := perm(ref) & 0o755
	if want == 0o700 {
		t.Skipf("umask leaves 0o755 at 0o700, the mode of the bug: no case tells them apart")
	}
	out := filepath.Join(parent, "site")
	var so, se bytes.Buffer
	if rc := serveRun(context.Background(), []string{"-export", out, dir}, &so, &se); rc != 0 {
		t.Fatalf("new OUT: exit %d, stderr %q", rc, se.String())
	}
	if got := perm(out); got != want {
		t.Errorf("new OUT: mode %v, want %v", got, want)
	}
	old := filepath.Join(parent, "old")
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(old, 0o750); err != nil {
		t.Fatal(err)
	}
	so.Reset()
	se.Reset()
	if rc := serveRun(context.Background(), []string{"-export", old, dir}, &so, &se); rc != 0 {
		t.Fatalf("existing OUT: exit %d, stderr %q", rc, se.String())
	}
	if got := perm(old); got != 0o750 {
		t.Errorf("existing OUT: mode %v, want %v", got, os.FileMode(0o750))
	}
	if got := dirNames(t, parent); !slices.Equal(got, []string{"old", "ref", "site"}) {
		t.Errorf("beside the exports: %q", got)
	}
}

// TestExportEqualsServe: each exported file equals the handler's body for its
// route, the export holds no other file, the "wrote" line names them in table
// order, and the export is still a bundle. A non-empty OUT, -addr with
// -export and an OUT with no parent are refused with nothing written.
func TestExportEqualsServe(t *testing.T) {
	for _, zone := range []bool{false, true} {
		dir, b := serveFixture(t, zone)
		parent := t.TempDir()
		out := filepath.Join(parent, "site")
		var so, se bytes.Buffer
		if rc := serveRun(context.Background(), []string{"-export", out + "/", dir}, &so, &se); rc != 0 {
			t.Fatalf("zone %v: exit %d, stderr %q", zone, rc, se.String())
		}
		h := reportHandler(os.DirFS(dir), b, testHost)
		var served []string
		for _, r := range reportRoutes {
			rec := serveReq(h, http.MethodGet, "/"+r.name, testHost)
			if rec.Code == 404 {
				continue
			}
			served = append(served, r.name)
			got, err := os.ReadFile(filepath.Join(out, r.name))
			if err != nil || !bytes.Equal(got, rec.Body.Bytes()) {
				t.Errorf("zone %v: exported %s differs from the served body (%v)", zone, r.name, err)
			}
		}
		if want := "wrote " + out + " (" + strings.Join(served, ", ") + ")\n"; so.String() != want {
			t.Errorf("zone %v: stdout %q, want %q", zone, so.String(), want)
		}
		sorted := slices.Sorted(slices.Values(served))
		if got := dirNames(t, out); !slices.Equal(got, sorted) {
			t.Errorf("zone %v: export holds %q, the server answers %q", zone, got, sorted)
		}
		if got := dirNames(t, parent); !slices.Equal(got, []string{"site"}) {
			t.Errorf("zone %v: beside the export: %q", zone, got)
		}
		if _, err := loadBundle(out, host.TraceForView); err != nil {
			t.Errorf("zone %v: the export is not a bundle: %v", zone, err)
		}
	}
	dir, _ := serveFixture(t, false)
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	if rc := serveRun(context.Background(), []string{"-export", empty, dir}, &so, &se); rc != 0 {
		t.Errorf("an empty OUT: exit %d, stderr %q", rc, se.String())
	}
	for _, c := range []struct {
		name string
		args func(parent string) []string
		want string
	}{
		{"non-empty OUT", func(p string) []string {
			os.Mkdir(filepath.Join(p, "out"), 0o755)
			os.WriteFile(filepath.Join(p, "out", "keep"), []byte("mine"), 0o644)
			return []string{"-export", filepath.Join(p, "out")}
		}, "exists and is not empty"},
		{"-addr with -export", func(p string) []string {
			return []string{"-addr", "127.0.0.1:0", "-export", filepath.Join(p, "out")}
		}, "do not go together"},
		{"OUT without a parent", func(p string) []string { return []string{"-export", filepath.Join(p, "no", "out")} }, "does not exist"},
		{"OUT names no directory", func(string) []string { return []string{"-export", ".."} }, "names no new directory"},
		{"OUT empty", func(string) []string { return []string{"-export", ""} }, "-export is empty"},
		{"OUT empty, = form", func(string) []string { return []string{"-export="} }, "-export is empty"},
	} {
		t.Run(c.name, func(t *testing.T) {
			parent := t.TempDir()
			args := c.args(parent)
			before := snapshot(t, parent)
			// A stopped context: a row that serves instead of refusing
			// prints its address and returns at once.
			stopped, cancel := context.WithCancel(context.Background())
			cancel()
			var so, se bytes.Buffer
			if rc := serveRun(stopped, append(args, dir), &so, &se); rc != 2 || so.Len() != 0 || !strings.Contains(se.String(), c.want) {
				t.Errorf("exit %d, stdout %q, stderr %q; want 2 and %q", rc, so.String(), se.String(), c.want)
			}
			if after := snapshot(t, parent); after != before {
				t.Errorf("the refusal wrote: before %q, after %q", before, after)
			}
		})
	}
}

// sameSizeEdits is, per bundleFiles row, an edit that keeps the file's size:
// a flipped letter, and for the document a changed value that still decodes.
var sameSizeEdits = map[string]func([]byte) []byte{
	"run.json": func(b []byte) []byte {
		return bytes.Replace(b, []byte(`"amd64"`), []byte(`"arm64"`), 1)
	},
	"trace.txt": flipLastLetter,
	"test.wasm": flipLastLetter,
	"zoneinfo":  flipLastLetter,
}

// TestServeFileEditedAfterLoad: a bundle file given a same-size edit after
// the load is refused at answer time, for every bundleFiles row (the
// document's edit still decodes, so only the comparison with the loaded
// document refuses it; the others keep their size, so only the hash does).
// The handler answers 500 for the file and HEAD; -export exits 2 having
// written some routes (before the first bundle file and before the last),
// and leaves no OUT and no temporary directory beside it.
func TestServeFileEditedAfterLoad(t *testing.T) {
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	for _, f := range bundleFiles {
		t.Run(f.name, func(t *testing.T) {
			edit := sameSizeEdits[f.name]
			if edit == nil {
				t.Fatalf("no same-size edit for bundle file %s", f.name)
			}
			dir, _ := serveFixture(t, true)
			parent := t.TempDir()
			out := filepath.Join(parent, "site")
			p, err := serveParse([]string{"-export", out, dir}, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			h := reportHandler(os.DirFS(dir), p.b, testHost)
			if rec := serveReq(h, http.MethodGet, "/"+f.name, testHost); rec.Code != 200 {
				t.Fatalf("GET /%s before the edit: %d", f.name, rec.Code)
			}
			path := filepath.Join(dir, f.name)
			old, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data := edit(old)
			if len(data) != len(old) || bytes.Equal(data, old) {
				t.Fatalf("the edit of %s changed its size or nothing", f.name)
			}
			if f.role == roleDoc {
				if d, err := viewer.DecodeReport(bytes.NewReader(data)); err != nil || d.Tool.Arch != "arm64" {
					t.Fatalf("the edited document does not decode to the edit: %v", err)
				}
			}
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
			for _, m := range []string{http.MethodGet, http.MethodHead} {
				if rec := serveReq(h, m, "/"+f.name, testHost); rec.Code != 500 || bytes.Contains(rec.Body.Bytes(), data) {
					t.Errorf("%s /%s after a same-size edit: %d, want 500 without the file", m, f.name, rec.Code)
				}
			}
			before := snapshot(t, parent)
			var so, se bytes.Buffer
			if rc := serveExec(stopped, p, &so, &se); rc != 2 || so.Len() != 0 || !strings.Contains(se.String(), f.name+" changed since the bundle was loaded") {
				t.Errorf("-export: exit %d, stdout %q, stderr %q; want 2 naming %s", rc, so.String(), se.String(), f.name)
			}
			if after := snapshot(t, parent); after != before {
				t.Errorf("-export left: before %q, after %q", before, after)
			}
		})
	}
}

// snapshot is every path under dir with its contents, as one string.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		b.WriteString(p + "\n")
		if !d.IsDir() {
			data, _ := os.ReadFile(p)
			b.Write(data)
		}
		return nil
	})
	return b.String()
}

// TestServeRefusesBadBundle: serve and -export exit 2 before listening or
// writing, one row per loadBundle check: integrity of each file, a header
// pair, the cut guard, the format, no document.
func TestServeRefusesBadBundle(t *testing.T) {
	edit := func(dir, name string, f func([]byte) []byte) {
		p := filepath.Join(dir, name)
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rewrite := func(dir string, doc *viewer.Report) {
		if err := writeBundle(dir, doc, map[bundleRole][]byte{}); err != nil {
			t.Fatal(err)
		}
	}
	rows := []struct {
		name   string
		break_ func(dir string, doc *viewer.Report)
		want   string
	}{
		{"test.wasm tampered", func(dir string, _ *viewer.Report) { edit(dir, "test.wasm", flipLastLetter) }, "test.wasm is damaged"},
		{"trace.txt tampered", func(dir string, _ *viewer.Report) { edit(dir, "trace.txt", flipLastLetter) }, "trace.txt"},
		{"zoneinfo tampered", func(dir string, _ *viewer.Report) { edit(dir, "zoneinfo", flipLastLetter) }, "zoneinfo is damaged"},
		{"header pair", func(dir string, doc *viewer.Report) { pairSetters["test"](doc); rewrite(dir, doc) }, "disagree on test"},
		{"cut guard", func(dir string, doc *viewer.Report) { doc.Trace.HeadBytes++; rewrite(dir, doc) }, "head_bytes"},
		{"format", func(dir string, _ *viewer.Report) {
			edit(dir, "run.json", func(b []byte) []byte {
				return bytes.Replace(b, []byte(viewer.ReportFormat), []byte("mangosim-report/2"), 1)
			})
		}, "mangosim-report/2"},
		{"no run.json", func(dir string, _ *viewer.Report) { os.Remove(filepath.Join(dir, "run.json")) }, "not a report bundle"},
	}
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			dir, doc := synthBundle(t, synthHeader(), []byte("line one\nline two\n"), []byte("PK zone database"))
			r.break_(dir, doc)
			var so, se bytes.Buffer
			if rc := serveRun(stopped, []string{dir}, &so, &se); rc != 2 || so.Len() != 0 || !strings.Contains(se.String(), r.want) {
				t.Errorf("serve: exit %d, stdout %q, stderr %q; want 2 before listening, %q", rc, so.String(), se.String(), r.want)
			}
			parent := t.TempDir()
			so.Reset()
			se.Reset()
			if rc := serveRun(context.Background(), []string{"-export", filepath.Join(parent, "site"), dir}, &so, &se); rc != 2 || so.Len() != 0 || !strings.Contains(se.String(), r.want) {
				t.Errorf("-export: exit %d, stdout %q, stderr %q; want 2, %q", rc, so.String(), se.String(), r.want)
			}
			if got := dirNames(t, parent); len(got) != 0 {
				t.Errorf("-export wrote %q", got)
			}
		})
	}
}
