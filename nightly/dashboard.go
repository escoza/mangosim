package nightly

import (
	"bytes"
	"html/template"
	"strings"
	"time"
)

// Dashboard renders the static page for one target: the latest run in full,
// the class database, and a table of earlier runs (history, oldest first,
// the latest run included). It is one self-contained file, no scripts and no
// network access; it is written to the run directory and to the target's
// index.html, and is not published anywhere.
//
// base is the path from the page to the run directory ("" for the page inside
// it, "<run-id>/" for the target's index.html), so the links resolve.
func Dashboard(latest *RunReport, db *DB, history []RunReport, base string) ([]byte, error) {
	var b bytes.Buffer
	err := dashTmpl.Execute(&b, struct {
		R       *RunReport  // the latest run
		Classes []Entry     // class database entries, open first (DB.Sorted)
		History []RunReport // earlier runs, oldest first, the latest included
		Queue   int         // open entries awaiting verification (DB.Queue)
		Base    string      // link prefix from the page to the run directory; "" = the page is inside it
	}{latest, db.Sorted(), history, db.Queue(), base})
	return b.Bytes(), err
}

func fmtDur(secs float64) string {
	d := time.Duration(secs * float64(time.Second)).Round(time.Second)
	return d.String()
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

var dashTmpl = template.Must(template.New("dash").Funcs(template.FuncMap{
	"short": short,
	"cls": func(s string) string {
		return strings.NewReplacer(" ", "-", "(", "", ")", "").Replace(strings.ToLower(s))
	},
	"mins": fmtDur,
	"add":  func(a, b int) int { return a + b },
	// cb bundles case rows with the link base for the "cases" template.
	"cb": func(rows []CaseResult, base string) any {
		return struct {
			Rows []CaseResult // cases to render
			Base string       // link prefix from the page to the run directory; "" = the page is inside it
		}{rows, base}
	},
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<title>mangosim nightly: {{.R.Target}}</title>
<style>
body{font:14px/1.4 system-ui,sans-serif;margin:2em auto;max-width:72em;padding:0 1em;color:#222}
h1{margin-bottom:.1em}h2{margin-top:1.6em;border-bottom:1px solid #ccc}
table{border-collapse:collapse;width:100%;margin:.5em 0}
th,td{text-align:left;padding:.25em .6em;border-bottom:1px solid #eee;vertical-align:top}
th{background:#f5f5f5}
code,.mono{font:12px ui-monospace,monospace}
.ok,.still-present,.clean,.fired{color:#0a6b2d}
.bad,.regressed,.gone,.changed,.quarantined,.failed,.fetch-failed,.silent{color:#b3261e;font-weight:600}
.warn{color:#9a6700}
.alarm{background:#fde8e6;border-left:4px solid #b3261e;padding:.4em .8em;margin:.3em 0}
.quiet{background:#e8f5e9;border-left:4px solid #0a6b2d;padding:.4em .8em}
.muted{color:#777}
</style></head><body>
<h1>{{.R.Target}}</h1>
<p class="muted">run <b>{{.R.RunID}}</b>, harness v{{.R.Harness}}, {{.R.Started.Format "2006-01-02 15:04 MST"}}, wall {{mins .R.WallSecs}} of a {{.R.Window}} window</p>

{{if .R.Alarms}}{{range .R.Alarms}}<div class="alarm">{{.}}</div>{{end}}{{else}}<div class="quiet">Quiet night: controls as expected, regression plans as expected, no determinism break.</div>{{end}}

<h2>Commit and build</h2>
<table>
<tr><th>upstream</th><td>{{.R.Upstream.Repo}} @ <code>{{.R.Upstream.Ref}}</code>{{if .R.Upstream.Pinned}} (pinned){{else}} (tracking){{end}}</td></tr>
<tr><th>commit tested</th><td><code>{{.R.Upstream.Commit}}</code> {{.R.Upstream.Subject}}</td></tr>
<tr><th>wasip1 build</th><td class="{{.R.Build.Status}}">{{.R.Build.Status}} in {{mins .R.Build.Secs}}{{if .R.Build.GuestSHA}}, guest sha256 <code>{{short .R.Build.GuestSHA}}</code>{{end}}{{if .R.Build.Failures}}; <b>{{.R.Build.Failures}}</b> consecutive failed builds{{end}}{{if .R.Build.FetchFailed}} (the fetch failed, not the build){{end}}</td></tr>
<tr><th>host</th><td><code>{{short .R.Host}}</code>, {{.R.Go}}</td></tr>
</table>
{{if .R.Build.Log}}<pre class="mono">{{.R.Build.Log}}</pre>{{end}}

<h2>Controls</h2>
{{if .R.Invalid}}<div class="alarm">INVALID NIGHT: {{.R.InvalidReason}}. No seeds were run and nothing was filed.</div>{{end}}
{{if .R.Frozen}}<div class="alarm">FROZEN: {{.R.FrozenReason}}. Hits are not filed until a human looks (<code>mangosim nightly -unfreeze</code>).</div>{{end}}
{{template "cases" (cb .R.Controls .Base)}}

<h2>Regression plans</h2>
{{template "cases" (cb .R.Regression .Base)}}

<h2>Seeds</h2>
<table>
<tr><th>range</th><td>{{.R.Seeds.From}}..{{.R.Seeds.To}} ({{.R.Seeds.Planned}} planned, {{.R.Seeds.Shards}} shards, j={{.R.Seeds.Jobs}})</td></tr>
<tr><th>run</th><td>{{.R.Seeds.Run}} in {{mins .R.Seeds.WallSecs}}, {{printf "%.2f" .R.Seeds.SeedsPerSec}} seeds/s</td></tr>
<tr><th>clean</th><td>{{.R.Seeds.Clean}}</td></tr>
<tr><th>bad (violations)</th><td>{{.R.Seeds.Bad}}</td></tr>
<tr><th>quarantined</th><td>{{.R.Seeds.Inconclusive}} inconclusive, {{.R.Seeds.Errors}} errored or timed out (never counted as clean or as hits)</td></tr>
{{if .R.Seeds.Skipped}}<tr><th>skipped</th><td class="warn">{{.R.Seeds.Skipped}}</td></tr>{{end}}
</table>

<h2>Hits of this run</h2>
{{if .R.Hits}}<table><tr><th>seed</th><th>replayed twice</th><th>classes</th><th>fault kinds</th><th>files</th></tr>
{{range .R.Hits}}<tr><td>{{.Seed}}{{if .Seeds}} (+{{len .Seeds}} grouped seeds, not replayed){{end}}</td>
<td class="mono">{{short .TraceSHA}}</td>
<td>{{range .Classes}}<div><code>{{.ID}}</code> {{.Class}}: <b>{{.Disposition}}</b><br><span class="mono muted">{{.Location}}</span>{{if .Shrunk}}<br>shrunk: <code>{{.Shrunk}}</code>{{end}}</div>{{end}}{{if .ShrinkNote}}<br><span class="muted">{{.ShrinkNote}}</span>{{end}}</td>
<td class="mono">{{if .ClassKinds}}{{range $c, $k := .ClassKinds}}<div>{{$c}}: {{range $k}}{{.}} {{end}}</div>{{end}}{{else}}{{range .FaultKinds}}{{.}} {{end}}{{end}}</td>
<td><a href="{{$.Base}}{{.Dir}}">{{.Dir}}</a></td></tr>{{end}}</table>
{{else}}<p class="muted">none</p>{{end}}
{{if .R.NonDeterministic}}<h2 class="bad">Determinism breaks (P0, not findings)</h2><table><tr><th>seed</th><th>detail</th></tr>
{{range .R.NonDeterministic}}<tr><td>{{.Seed}}</td><td>{{.Detail}}</td></tr>{{end}}</table>{{end}}

{{if .R.Quarantine}}<h2>Quarantine: needs harness work</h2><table><tr><th>seed</th><th>kind</th><th>reason</th></tr>
{{range .R.Quarantine}}<tr><td>{{.Seed}}</td><td>{{.Kind}}</td><td class="mono">{{.Reason}}</td></tr>{{end}}</table>{{end}}

<h2>Classes</h2>
<p class="muted">{{.Queue}} in the verification queue. New classes per night are capped; the rest are deferred.</p>
{{if .Classes}}<table><tr><th>id</th><th>class</th><th>status</th><th>first</th><th>last</th><th>nights</th><th>failing seeds</th></tr>
{{range .Classes}}<tr><td><code>{{.ID}}</code></td><td>{{.Class}}<br><span class="mono muted">{{.Location}}</span></td><td>{{.Status}}</td>
<td>{{.FirstRun}}<br><code>{{short .FirstCommit}}</code> seed {{.FirstSeed}}</td><td>{{.LastRun}}<br><code>{{short .LastCommit}}</code></td><td>{{.Nights}}</td><td>{{.SeedCount}}</td></tr>{{end}}</table>
{{else}}<p class="muted">none yet</p>{{end}}

<h2>History</h2>
<table><tr><th>run</th><th>commit</th><th>build</th><th>seeds</th><th>seeds/s</th><th>bad</th><th>quarantined</th><th>new classes</th><th>alarms</th></tr>
{{range .History}}<tr><td>{{.RunID}}</td><td><code>{{short .Upstream.Commit}}</code></td><td class="{{.Build.Status}}">{{.Build.Status}}</td><td>{{.Seeds.Run}}</td><td>{{printf "%.2f" .Seeds.SeedsPerSec}}</td><td>{{.Seeds.Bad}}</td><td>{{add .Seeds.Inconclusive .Seeds.Errors}}</td><td>{{.NewClasses}}</td><td>{{len .Alarms}}</td></tr>{{end}}</table>
</body></html>
{{define "cases"}}{{if .Rows}}<table><tr><th>name</th><th>expected</th><th>status</th><th>observed</th><th>trace</th></tr>
{{range .Rows}}<tr><td>{{.Name}}</td><td>{{.Expect}}{{if .Class}} ({{.Class}}){{end}}</td><td class="{{cls .Status}}">{{.Status}}</td>
<td>{{.Observed}}{{if .Classes}}: {{range .Classes}}{{.}} {{end}}{{end}}{{if .Detail}}<br><span class="mono muted">{{.Detail}}</span>{{end}}</td>
<td class="mono">{{short .TraceSHA}}{{if .Trace}} <a href="{{$.Base}}{{.Trace}}">trace</a>{{end}}</td></tr>{{end}}</table>{{else}}<p class="muted">none configured</p>{{end}}{{end}}
`))
