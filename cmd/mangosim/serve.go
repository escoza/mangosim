package main

// mangosim serve (experimental): the report bundle as a web site (run report
// plan, "Server-side rendering"). One table, reportRoutes, names every path
// the server answers; the handler, -export and the pages' references
// (viewer.ReportLinks) all go through it, so the served site and the exported
// one cannot differ (TestExportEqualsServe). A request re-checks the file it
// answers through readBundleFile (still a regular file — not a link, a FIFO, a
// device or a directory — still within its cap, still the size the document
// records, still its hash), so a bundle replaced or edited after the load is
// refused, not served. The server listens on loopback only, answers GET and
// HEAD only, and refuses a request whose Host is not its listen address.

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// reportRoute is one file the server answers at /<name> and -export writes
// as OUT/<name>.
type reportRoute struct {
	name  string                                      // the URL path without its leading slash; the exported file's name
	ctype string                                      // the Content-Type header
	body  func(fsys fs.FS, b *bundle) ([]byte, error) // the answer; errNoRoute when this bundle has no such file
}

// errNoRoute is a route this bundle has no file for (zoneinfo of a run that
// mounted none): 404, and -export writes no file.
var errNoRoute = errors.New("not in this bundle")

// bundleTypes is the Content-Type of each bundle file's role.
var bundleTypes = map[bundleRole]string{
	roleDoc:   "application/json",
	roleTrace: "text/plain; charset=utf-8",
	roleWasm:  "application/wasm",
	roleZone:  "application/octet-stream",
}

// reportRoutes is every path serve answers, in the order -export writes and
// names them: the server page, the shell, the two assets, then one row per
// bundleFiles row.
var reportRoutes = func() []reportRoute {
	const html = "text/html; charset=utf-8"
	rows := []reportRoute{
		{"index.html", html, func(_ fs.FS, b *bundle) ([]byte, error) {
			var w bytes.Buffer
			err := viewer.RenderReport(&w, b.doc, b.trace)
			return w.Bytes(), err
		}},
		{"client.html", html, func(_ fs.FS, b *bundle) ([]byte, error) {
			var w bytes.Buffer
			err := viewer.RenderReportShell(&w, b.doc.Format)
			return w.Bytes(), err
		}},
		{"report.js", "text/javascript; charset=utf-8", func(fs.FS, *bundle) ([]byte, error) { return viewer.ReportAsset("report.js") }},
		{"report.css", "text/css; charset=utf-8", func(fs.FS, *bundle) ([]byte, error) { return viewer.ReportAsset("report.css") }},
	}
	for _, f := range bundleFiles {
		rows = append(rows, reportRoute{f.name, bundleTypes[f.role], func(fsys fs.FS, b *bundle) ([]byte, error) { return bundleBody(fsys, b, f) }})
	}
	return rows
}()

// bundleBody is bundle file f as the loaded bundle b recorded it, read from
// fsys through readBundleFile (the same fs.Lstat-guarded reader loadBundle
// uses, R22). A non-regular file (a link, a FIFO, a device, a directory) or
// one whose size changed is refused before it is read; a regular file of the
// recorded size must still match what b recorded: the document must still
// decode to b's, any other file must still have the sha256 and size the
// document lists.
func bundleBody(fsys fs.FS, b *bundle, f bundleFile) ([]byte, error) {
	if f.role != roleDoc && !bundleHas(f.role, b.h) {
		return nil, errNoRoute
	}
	wantSize := int64(-1)
	if f.role != roleDoc {
		recorded, ok := docRowSize(b, f.name)
		if !ok {
			return nil, fmt.Errorf("bundle file %s is not in the document", f.name)
		}
		wantSize = recorded
	}
	data, err := readBundleFile(fsys, f, wantSize)
	if err != nil {
		return nil, err
	}
	if f.role == roleDoc {
		if d, err := viewer.DecodeReport(bytes.NewReader(data)); err != nil || !reflect.DeepEqual(d, b.doc) {
			return nil, fmt.Errorf("bundle file %s changed since the bundle was loaded", f.name)
		}
		return data, nil
	}
	for _, r := range b.doc.Files {
		if r.Name == f.name && r == fileRow(f.name, data) {
			return data, nil
		}
	}
	return nil, fmt.Errorf("bundle file %s changed since the bundle was loaded", f.name)
}

// docRowSize is the size the document records for the bundle file named name,
// and whether the document lists it.
func docRowSize(b *bundle, name string) (int64, bool) {
	for _, r := range b.doc.Files {
		if r.Name == name {
			return r.Size, true
		}
	}
	return 0, false
}

// policyRE finds a page's Content-Security-Policy meta element; the server
// sends the same policy as a header.
var policyRE = regexp.MustCompile(`<meta http-equiv="Content-Security-Policy" content="([^"]*)">`)

// reportHandler answers the reportRoutes of bundle b, whose files are in
// fsys, to requests whose Host is addr (the listen address): GET and HEAD
// only, no Last-Modified, never cached, never sniffed.
func reportHandler(fsys fs.FS, b *bundle, addr string) http.Handler {
	routes := map[string]reportRoute{}
	for _, r := range reportRoutes {
		routes["/"+r.name] = r
	}
	routes["/"] = routes["/"+reportRoutes[0].name]
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if req.Host != addr {
			http.Error(w, "this server answers only to "+addr, http.StatusMisdirectedRequest)
			return
		}
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "GET and HEAD only", http.StatusMethodNotAllowed)
			return
		}
		r, ok := routes[req.URL.Path]
		if !ok {
			http.NotFound(w, req)
			return
		}
		data, err := r.body(fsys, b)
		if errors.Is(err, errNoRoute) {
			http.NotFound(w, req)
			return
		}
		if err == nil && strings.HasPrefix(r.ctype, "text/html") {
			m := policyRE.FindSubmatch(data)
			if m == nil {
				err = fmt.Errorf("%s has no policy", r.name)
			} else {
				w.Header().Set("Content-Security-Policy", string(m[1]))
			}
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", r.ctype)
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		if req.Method == http.MethodGet {
			w.Write(data)
		}
	})
}

// servePlan is a parsed, validated serve command line.
type servePlan struct {
	dir    string  // the bundle directory
	addr   string  // the loopback address to listen on; unused with -export
	export string  // -export's OUT, cleaned; "" serves
	b      *bundle // the loaded, checked bundle
}

// serveParse parses the arguments and checks the address, OUT and the bundle
// (R22): any error here is exit 2, before listening or writing.
func serveParse(args []string, stderr io.Writer) (*servePlan, error) {
	fl := flag.NewFlagSet("serve", flag.ContinueOnError)
	fl.SetOutput(stderr)
	addr := fl.String("addr", "127.0.0.1:0", "loopback address to listen on (127.0.0.1 or ::1; port 0 picks one)")
	export := fl.String("export", "", "write what the server would answer, one file per path, into this new directory instead of serving; must not exist or be empty")
	fl.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim serve [-addr HOST:PORT] DIR")
		fmt.Fprintln(stderr, "       mangosim serve -export OUT DIR")
		fmt.Fprintln(stderr, "experimental: serves the report bundle in DIR (written by mangosim report) on a")
		fmt.Fprintln(stderr, "loopback address: the report page at /, the page your browser draws at")
		fmt.Fprintln(stderr, "/client.html, and the bundle's files. It prints the address; Ctrl-C stops it.")
		fmt.Fprintln(stderr, "-export writes the same answers as files, a static site that is still a bundle.")
		fmt.Fprintln(stderr, "Exit 0 served or wrote it, 2 refused.")
		fl.PrintDefaults()
	}
	var rest []string
	for len(args) > 0 {
		if err := fl.Parse(args); err != nil {
			return nil, err
		}
		if fl.NArg() == 0 {
			break
		}
		rest = append(rest, fl.Arg(0))
		args = fl.Args()[1:]
	}
	if len(rest) != 1 {
		fl.Usage()
		return nil, errors.New("want one bundle directory")
	}
	p := &servePlan{dir: rest[0], addr: *addr}
	// The mode is whether -export was given, not its value: an empty -export
	// (an unset variable in a script) is refused, never served.
	set := map[string]bool{}
	fl.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["export"] {
		if set["addr"] {
			return nil, errors.New("-addr and -export do not go together: -export serves nothing")
		}
		out, err := exportTarget(*export)
		if err != nil {
			return nil, err
		}
		p.export = out
	} else if err := loopbackAddr(p.addr); err != nil {
		return nil, err
	}
	b, err := loadBundle(p.dir, host.TraceForView) // serve shows the bundle; it runs nothing
	if err != nil {
		return nil, err
	}
	p.b = b
	return p, nil
}

// loopbackAddr refuses an address whose host is not a loopback IP literal:
// an empty host and 0.0.0.0 listen on every interface, a name may resolve
// anywhere.
func loopbackAddr(addr string) error {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("-addr %s: %w", addr, err)
	}
	if ip := net.ParseIP(h); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("-addr %s: serve listens on loopback only; give 127.0.0.1:PORT or [::1]:PORT", addr)
	}
	return nil
}

// exportTarget is -export's OUT cleaned, refused when it is empty, exists and
// is not empty, names no new directory, or its parent does not exist.
func exportTarget(out string) (string, error) {
	if out == "" {
		return "", errors.New("-export is empty; give the new directory to write the site into")
	}
	out = filepath.Clean(out)
	if b := filepath.Base(out); b == "." || b == ".." || b == string(filepath.Separator) {
		return "", fmt.Errorf("-export %s names no new directory; give a path that ends in the site's name", out)
	}
	if ents, err := os.ReadDir(out); err == nil && len(ents) > 0 {
		return "", fmt.Errorf("%s exists and is not empty; give an -export that does not exist", out)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if fi, err := os.Stat(filepath.Dir(out)); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("the directory to hold %s does not exist", out)
	}
	return out, nil
}

// exportBundle writes each reportRoutes row's answer for bundle b, whose
// files are in fsys, into a temporary sibling of out and renames it onto out.
// It returns the names written, in table order.
func exportBundle(fsys fs.FS, b *bundle, out string) ([]string, error) {
	// The site is a directory made with os.Mkdir inside a private temporary
	// one, so it gets 0o755 less the umask, as mkdir(1) gives; os.MkdirTemp's
	// own directory is 0o700 and would hide the site from a web server.
	tmpDir, err := os.MkdirTemp(filepath.Dir(out), "."+filepath.Base(out)+".tmp-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	tmp := filepath.Join(tmpDir, "site")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		return nil, err
	}
	var names []string
	for _, r := range reportRoutes {
		data, err := r.body(fsys, b)
		if errors.Is(err, errNoRoute) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.name, err)
		}
		if err := os.WriteFile(filepath.Join(tmp, r.name), data, 0o644); err != nil {
			return nil, err
		}
		names = append(names, r.name)
	}
	// os.Remove removes only an empty directory: an OUT that gained files
	// since exportTarget looked is not replaced. The site keeps an existing
	// OUT's mode.
	if fi, err := os.Lstat(out); err == nil && fi.IsDir() {
		if err := os.Chmod(tmp, fi.Mode().Perm()); err != nil {
			return nil, err
		}
		if err := os.Remove(out); err != nil {
			return nil, err
		}
	}
	if err := os.Rename(tmp, out); err != nil {
		return nil, err
	}
	return names, nil
}

// serveCmd is `mangosim serve`; Ctrl-C stops the server with exit 0.
func serveCmd(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return serveRun(ctx, args, stdout, stderr)
}

// serveRun is serveCmd until ctx is done. Exit 0 served (until ctx) or
// wrote the export, 2 refused.
func serveRun(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	p, err := serveParse(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "mangosim serve: %v\n", err)
		return 2
	}
	return serveExec(ctx, p, stdout, stderr)
}

// serveExec writes plan p's export, or serves it until ctx is done. It reads
// the files again from p.dir, so a file edited since serveParse loaded the
// bundle is refused (bundleBody). Exit 0 served or wrote, 2 refused.
func serveExec(ctx context.Context, p *servePlan, stdout, stderr io.Writer) int {
	fsys := os.DirFS(p.dir)
	if p.export != "" {
		names, err := exportBundle(fsys, p.b, p.export)
		if err != nil {
			fmt.Fprintf(stderr, "mangosim serve: %v\n", err)
			return 2
		}
		fmt.Fprintf(stdout, "wrote %s (%s)\n", p.export, strings.Join(names, ", "))
		return 0
	}
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim serve: %v\n", err)
		return 2
	}
	srv := &http.Server{Handler: reportHandler(fsys, p.b, ln.Addr().String())}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	fmt.Fprintf(stdout, "serving %s at http://%s/ (client-side page: /client.html); Ctrl-C stops it\n", p.dir, ln.Addr())
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "mangosim serve: %v\n", err)
		return 2
	}
	return 0
}
