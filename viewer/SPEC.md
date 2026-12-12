# viewer: spec

Status: pilot spec (Code of Code section D, an experiment). Read this before
changing `viewer`; update it in the same PR as any behaviour change.
The behaviour reference (formerly `README.md`) is the appendix.

## Purpose

Render one mangosim trace as one self-contained HTML page: node
lanes, delivered segments, faults and the checker's violations, with
click-through to the trace line (`viewer.go:1-14`). It is a view: it must
not run a simulation, own an invariant, or reach the network.

## Interface

- `Render(w, trace, title, rec Recorded) error` writes the page: the
  embedded `template.html` with the JSON of `ParseRecorded(trace, title,
  rec)` in its single data slot. The only caller outside the package is
  `mangosim view` (`cmd/mangosim/view.go`), which passes what
  `readRecorded` (`view_record.go`) read — from the `faults.json` beside the
  trace, or, for an exec trace, from the test binary's own verdict lines in
  the trace itself; the viewer's own tests pass `Recorded{}`.
- `Recorded` is what the run itself recorded: its violation lines
  (`RecordedHit`), why it was inconclusive, its seed, whether the file
  was a fault plan (`Plan`), and why the sweep could not generate the
  plan (`NoPlan`: the sweep targets write that error alone in the plan's
  place). `ParseRecorded` folds it into `Model.Hits`
  (a `Hit` has `Src` "run" or "view", and `Before`, the up to
  `beforeFaults` fault lines at or before the hit, oldest first) and sets
  `Model.Run` (`RunRecord`: `State` none, plan, noplan, clean, failed or
  inconclusive; plan and noplan say nothing about the verdict). `Parse(trace, title)` is `ParseRecorded` with
  `Recorded{}`. `ParseRecorded` is an error for a plan that carries a
  verdict, for a no-plan note that carries a verdict or a seed, for a record whose seed differs from a header's, and for a hit
  whose caller line is outside the trace (code-of-code R20: no page from a
  record it cannot trust).
- `Parse(trace, title) *Model` builds the model (`viewer.go:174`). `Model`,
  `Header`, `Lane`, `Inc`, `Band`, `Seg`, `Mark`, `EventKind`, `Op`, `Hit`,
  `Group`, `Checks` and `RunRecord` are its JSON shape. `Model.Kinds` lists the event
  kinds of the trace's `EV <kind>` lines with their counts, sorted by name;
  a `Mark` of kind `event` carries its kind in `Name`, and a merged mark
  (`bucketMarks`) the lines it stands for in `Count`.
- The run report has one document and two renderers (`report.go`).
  `run.json` (format `ReportFormat`, `mangosim-report/1`) is the
  `Report` struct encoded as JSON, and `Report` with its parts
  (`ReportText`, `ReportTool`, `ReportHashes`, `ReportKV`, `ReportFile`,
  `ReportTrace`) is the only statement of that format. The user-facing field
  table is `docs/report-format.md`, held to `Report` by
  `TestReportFormatDocMatchesStruct`. Every scalar is a
  JSON string or bool (64-bit integers carry `,string`), every list is an
  array of objects (`TestReportFieldsAreStrings`). `DecodeReport` is the
  one strict reader: one JSON value, an object, a known format (else
  `ErrReportFormat`, naming the known formats), no unknown, case-variant,
  missing or null keys (`analysis` is the one optional key: absent means
  no section), canonical decimals only, kind `exec`, and value
  rules (`TestDecodeReport`). Every key and every string value holds
  graphic characters only (`CheckGraphic`, `unicode.IsGraphic`: no line
  break, tab, escape byte or bidi override), except the run's own text
  (`ReportFreeText`: `reason`, `output.head`, `output.tail`, `analysis`,
  which mangosim replay never prints); `hashes.*` are lowercase hex sha256s; and
  `checkTool`: `tool.os` and `tool.arch` a `[a-z0-9]+` word,
  `tool.install_version` is `InstallVersion(tool.host)` (what mangosim
  report writes: `go install ...@<host>` builds the one host the replay
  takes) or `InstallVersion(tool.module_version)` (what report wrote
  before, so those bundles still read),
  `tool.host` one version token, `tool.go` a Go version (its GOEXPERIMENT list may hold commas) and one
  token beside an install version. mangosim replay applies `CheckGraphic` to
  the bundle's trace header too, so no string it prints from a bundle holds
  a line break or an escape (`TestReplayBundleGraphicFields`). A present
  `analysis` meets `CheckAnalysis`: at least one visible character (not
  empty, white space or format characters only), not the text `0` (the
  slot rule reads it as off, so no page would show it), valid UTF-8, and at
  most `MaxAnalysisBytes` (64 KiB); `mangosim report -analysis FILE` applies
  the same check to its file, the one place the analysis comes from, and
  refuses the flag given with no file.
- `RenderReport(w, *Report, trace) error` is the server renderer: the
  embedded `report.html` run through html/template, with the trace slices
  cut from `trace` by the document's stored cut. `RenderReportShell(w,
  format)` writes the same template with no data (main hidden), which the
  browser renderer `report.js` fills from `run.json` and the files beside
  it; `ReportAsset` serves `report.js` and `report.css`. Both renderers
  follow the slot attributes of the template (`data-f`, `data-if`,
  `data-unless`, `data-each`, `data-except`, `data-slice`, `data-file`,
  `data-cut`, `data-doc`, `data-format`, `data-cap`; the `slotKinds` table,
  `TestReportSlotConventions`, `TestReportScriptSlotKinds`), and
  `report.js` names no document field but the cut's
  (`TestReportScriptNamesNoField`). `ReportLinks` is the list of bundle
  files the pages link to. The bundle-files sentence links `noteLinks`
  (`run.json`, `test.wasm`, `trace.txt`) and then names, as text and in the
  document's order, every file of the document's list that is not one of
  them (`unlinked`; the shell's list leaves the same names out by
  `data-except`, which is `noteLinks`): a bundle that holds `zoneinfo` says
  so, and a file a bundle may lack is never linked. With no such file,
  nothing follows the sentence.
- `Cut(trace) ReportTrace` computes the trace cut once, at write time: a
  trace over `maxInlineTrace` (4 MiB) is shown as its first and last lines
  (at most 2,000 each and at most half the cap in bytes each, so a trace of
  few long lines is cut too) with a line saying how many lines are omitted
  and that `trace.txt` in the bundle is complete; over the cap, at least
  one line is always omitted. Readers never re-cut: `CheckCut(cut,
  fileLen)` is the single guard both renderers apply (no negative value,
  head plus tail within the cap and within the file, `bytes` equal to the
  file's length; else `ErrCut` and nothing is written,
  `TestReportCutGuard`). `InstallVersion(v)` is the version the install
  line names, empty for a non-release build.
- A leading `# mangosim-trace-header` line is parsed into `Model.Header` and
  stays line 1 of the line pane, so line numbers match the file
  (`Parse`; `TestHeaderLine`). The checker gets the trace without it.
  The viewer does not check the header's version (it keeps no dependency
  on `host`): `mangosim view` refuses a header or embedded plan whose version
  is above the one this release reads (`host.CheckTraceVersion`), exit 1,
  before it calls `Render` (`TestNewerTraceRefused`, cmd/mangosim). The
  header magic is spelled only here and in `host/header.go`
  (`TestTraceHeaderReaders`, internal/codecheck).

## Invariants

1. **One source of truth for violations.** The page's hits have two
   sources, `checker.Check` and the run's record, and the viewer decides
   nothing: it has no check of its own — `Parse` calls
   `checker.Check(body, servers)` once (`viewer.go:414`)
   and localizes each reported violation string to trace lines through the
   `rules` table. `TestEveryViolationFormatLocalized` fails when a violation
   format in `checker/checker.go` has no rule; `TestEveryCheckerClass`
   requires the viewer to show exactly as many hits as the checker reports.
   The hits the run recorded (`Src` "run") are added, never merged into or
   dropped for the viewer's own: every recorded violation line is one run hit
   with the run's own text (`TestRecordedFoldKeepsEveryViolation`), a
   token from it (`effect "<id>"`, a scope, a node) selects trace lines
   only by an exact match of that token's node and incarnation
   (`TestRecordedTokenMatcher`), and a recorded violation with no line in
   the trace is a hit with no line, "checked at the end of the run"
   (`TestRecordedCallerLines`). A fault plan is never a verdict
   (`TestRecordedStates`, `TestViewRecordStateMatrix`). What the run recorded
   is the edge's reading, not the viewer's: for a sim sweep it is the
   `faults.json` beside the trace, for an exec run the test binary's own
   verdict lines in the trace, which `cmd/mangosim` reads with plainOut's
   framing reader (`plainFrame`, `plainClean`) — one hit per
   `--- FAIL: <test>` and one per `panic:` line, and, when the output holds
   neither, an inconclusive note pointing at exec's report: an exec trace
   never reads clean, since exec writes one only for a run that did not pass
   (`TestViewExecHitsUnit`, `TestViewExecFailE2E`). `TestExecVerdictReader`
   runs that reader beside exec's own classifier over a generated corpus and
   requires agreement.
2. **What ran is always stated.** `Model.Checks` carries the classes that
   ran, the assumed server count, the summary and the warnings; a trace with
   no raft events reads "NOT CHECKED", never "clean". Test:
   `TestChecksAlwaysStated`.
3. **Server count is inferred from the trace**: the node that wrote `H`
   lines is the client and its id is the number of servers; with no client,
   the highest lane plus one (`viewer.go:404-409`).
4. **The page is self-contained.** The template has exactly one inline
   script and nothing that fetches, links or imports; trace text and title
   cannot break out of the data slot or the title (`</` is escaped, the
   title is HTML-escaped, the slot is split before the title is filled).
   Tests: `TestSelfContained`, `TestPlaceholderCollision`.
   The report pages keep these properties, each with its own test: the
   server page has no script and the shell loads only `report.js`, both
   load only `report.css` (`TestSelfContained`, which walks every embedded
   `*.html`); the only links are `#anchors` and the names in `ReportLinks`
   (`TestReportLinks`); data sits only in element text and the `<title>`,
   never inside a tag and never in a `<style>`
   (`TestReportNoDataInAttributes`); hostile data in any field adds no
   markup (`TestReportHostileData`); `report.js` writes only `textContent`
   and `hidden` and has no network, markup or navigation call
   (`TestReportScriptTokens`). Each page carries its exact content security
   policy, without `'unsafe-inline'`, inside `<head>` before the style
   (`TestReportPolicyInEffect`). `TestReportShowsEveryField` requires a
   field on the page or an entry in a named allow-list with a reason.
   `TestReportRenderersAgree` (headless Chromium, skipped without
   `MANGOSIM_CHROMIUM`; not in `e2e-tests.txt`, because the gate boxes have
   no Chromium) requires both renderers to produce the same `<main>`.
   The analysis, when the document has one, is the page's last section, a
   fixed label and the text escaped in a `div.pre`; with no key there is no
   section and no label, in both renderers (`TestReportAnalysis`, and the
   browser test's analysis rows).
5. **Unknown lines are kept, not dropped.** They show in the line pane and
   a line not in tracef's exact shape draws nothing — even where the regex
   reader drew it (KILLx, CRLF, a who padded wrong) — while the end time and
   the lanes follow the regex reader's prefix for every timed line, whatever
   `trace.Parse` made of the rest: a `%d.%09d` time, one space, then the run
   of bytes outside `\s` (" \t\n\f\r"; a `\v` is not whitespace there), so a
   who holding `\t`, `\r`, `\f` or `\v` still counts the line's end time and,
   when it parses as a node, its lane (`Parse` doc, `timedPrefix`). When the
   two readings of the who disagree — the who holds a `\t`, `\f` or `\r`
   before a non-space byte, so `timedPrefix`'s token is a proper prefix of
   `trace.Parse`'s — the line belongs to this same deliberate class: it
   counts for the end time and the lanes and draws nothing. An empty
   trace still renders (`TestEmptyTrace`); an 8k-line trace renders quickly
   (`TestLargeTrace`).
   **A guest line always draws at most one mark.** An event line is an event
   first, before anything else the line holds or ends in (`eventKind`, asked
   ahead of the fault and the warn case): its message is `EV`, white space
   (Go regexp's `\s`, ` \t\n\f\r`, at least one byte), a kind (the first run
   of bytes outside that set) and anything. That is the message half of the
   kit's `evRE` (`checker.ParseEvents`, the reader that gives an EV line its
   meaning); `TestEventClassIsTheKits` keeps the same lines events for both,
   of the same kind: no case variant, extension or other position of `EV` is
   an event, a `\v` or a non-ASCII space is inside the kind rather than a
   separator, and a bare `EV` is output. So `EV conn result=refused` is an
   event of kind `conn`, not a fault, `EV io err=[ERROR]` an event of kind
   `io`, not a warning, and the kind of each reaches `Model.Kinds`. The
   fields after the kind are the kit's to judge: a line it cannot read it
   reports as a malformed event and drops; the page still draws the event.
   A guest line that is no event and that none of the op and raft cases took
   draws one guest mark (`guestMark`): `warn` for a line holding `[WARN]` or
   `[ERROR]`, as the regex reader drew it; `assert` for a `VIOLATION <msg>`
   line (the shape sim's built-in check reads, the space included: a bare
   `VIOLATION` is output); and `out` for anything else the guest printed.
   The regex reader is frozen and still draws an `EV` line that ends in
   `refused` or holds `[WARN]`/`[ERROR]` as a fault or a warning: those
   lines are the diff rows of `TestParseLineShapes`. The guest marks are
   bounded once the end time is
   known (`bucketMarks`): `out` marks, and `event` marks when there are more
   than 50,000 of them, are merged to at most one per lane (and event kind)
   per 1/4000 of the run's virtual duration, in integer ns; the first line
   of a bucket keeps the mark and `Count` says how many lines merged into
   it. Marks stay in time order (the page's `lowerBound` window), every line
   is still stood for, and no kind disappears (`TestEventMarks`,
   `TestGuestLineOneMark`, `TestOutMarksBucketed`, `TestOutMarksBounded`,
   `TestMarksSorted`, `TestKindsSurviveBucketing`; on every recorded trace
   of the repo's testdata, `checkGuestMarks` inside
   `TestParseMatchesFieldsReaderOnTestdata`). The regex reader of the
   differential tests predates the guest marks and stays frozen: the two
   readers are compared with the guest marks stripped from both
   (`withoutGuestMarks`). The page draws the guest marks in the `warn` row
   of their lane, one colour per event kind by its index in `Model.Kinds`,
   with one checkbox per kind (a text filter above 12 kinds) and an
   "output" checkbox that is on only when the trace has no `EV` line; it
   skips a guest mark that lands on the pixel, lane and kind of one it just
   drew.

## Determinism and trace obligations

Output is a pure function of `(trace, title)`: no clock reads, randomness
or environment in `Render`; ordering of hits and lines is by explicit
`sort` calls (`viewer.go:628-682`). `Model.Kinds` is kept sorted by name
and the mark buckets are integer nanoseconds over the run's end time, so
the page's colours and merged marks do not depend on a map's order or on a
float (`TestRenderTwiceIdentical`, `TestRecordedRenderTwiceIdenticalAndSelfContained`).
The run record is an input like the title: the same
`(trace, title, rec)` gives the same bytes, and `Before` is built from the
sorted fault marks. `time` is imported only for
`time.ParseDuration` of trace timestamps (`viewer.go:211`). The one
nondeterminism is cost: `checker.Check` may spend its porcupine time budget
(see `checker/SPEC.md`), so a hard history can make `mangosim view` slow and
add a "timed out" warning to the page. The viewer reads trace line formats
(`LEADER`, `APPEND`, `APPLY`, `CHAIN`, `LOG`, `H`, `deliver`, `plan ...`,
`PAUSE`); a change to those formats in the host or guest must update
`trace.Parse` (the line reader every line goes through) and the message
regexps and rules table in the same PR. The old regex reader is kept as
`parseFields` in `viewer_diff_test.go`, and
`TestParseMatchesFieldsReaderOnTestdata` fails when the two readers disagree
on any recorded trace.

## Non-goals

- No checks, no verdict of its own, no network, no server. The guest's
  `EV` lines are drawn as marks (invariant 5), but the kit's verdict on
  them appears only as the checker reports it (`kit_test.go`).
- Not a trace editor or diff tool.

## Covers

- `Render`, `Parse`, `ParseRecorded`, `Recorded`, `RecordedHit`,
  `RunRecord`, `RenderReport`, `RenderReportShell`, `ReportAsset`,
  `DecodeReport`, `Cut`, `CheckCut`, `CheckAnalysis`, `MaxAnalysisBytes`,
  `InstallVersion`
- `Report`, `ReportText`, `ReportTool`, `ReportHashes`, `ReportKV`,
  `ReportFile`, `ReportTrace`, `ReportLinks`, `noteLinks`, `unlinked`,
  `ReportFormat`, `ErrReportFormat`, `ErrCut`
- `Model`, `Checks`, `Header`, `Lane`, `Inc`, `Band`, `Seg`, `Mark`,
  `EventKind`, `Op`, `Hit`, `Group`, `eventKind`, `guestMark`, `bucketMarks`

## Appendix: behaviour reference (formerly README.md)

```
go run ./cmd/mangosim raftsim -wasm raft-4c8f61a.wasm -seed 1 -trace t.txt   # the #695 reproduction
go run ./cmd/mangosim view t.txt                                        # writes t.html
go run ./cmd/mangosim view -o out.html t.txt
```

The output is one file with inline CSS and JS: no network access, no CDN, no server. It reads only the trace, so it works on any trace the host wrote (kv or raft). A `# mangosim-trace-header` line (host D1) is kept as line 1 and summarised in the page title.

- **Lanes:** one per node, with a bar per incarnation (`n2.0`, `n2.1`, ...) and the client's operations (green ok, red fail, amber indeterminate).
- **Segments:** each delivered TCP segment is a rung from the sender lane to the receiver lane at its delivery time.
- **Faults:** bands for partitions, one-way cuts, isolated leaders, pauses and kills (until the next spawn); a power loss on an already-down process (`KILL (power loss, process down)`) adds only its fault mark — the node's open down band stands, since the process state does not change; a kill deferred past an fsync (`KILL (deferred: fsync in progress)`) opens its band at its death line `KILL (after fsync)`, not at the kill; marks for kills, clock steps, disk crashes, lost fsyncs; the network lane shows drops, partition holds, resets and refused dials.
- **Raft events:** leader flags, `APPEND` ticks, `APPLY` ticks, WARN/ERROR lines.
- **Guest events, assertions and output:** every `EV <kind>` line (`mangosim.Event`) is a small mark of its kind's colour in the `WARN` row of its lane, whatever else the line holds or ends in (`EV conn result=refused` is the service's event, not an injected fault), with a checkbox per kind above the timeline (a text filter above 12 kinds); a `VIOLATION <msg>` line is a red mark; every other guest line is a small grey mark, shown by the "output" checkbox, which is on only when the trace has no `EV` line. Many lines of one lane inside 1/4000 of the run draw as one mark, standing for its first line; the tooltip says how many lines it holds. A click on any of them goes to its trace line.
- **Invariant hits: one source of truth.** The viewer has no checks of its own. It calls `checker.Check` (the call `raftsim` makes) on the trace and shows every violation it returns: linearizability (porcupine), election safety, state machine safety, state machine chain, acked write never applied (the ACK line plus whatever sits at that index instead), acked write lost (APPLY form and final-log form), acked write lost everywhere (the ACK line plus each named final DUMP line), leader completeness (the APPLY lines at the index plus the APPEND lines at it, of every term), log matching on every stored entry, log matching on the final log dumps (the #721 class) and committed entry lost. Each violation is mapped to the trace lines it is about (the LEADER, APPEND, APPLY or LOG lines involved) and boxed; consecutive indexes merge, so #695 shows as `log matching (131-133, t4)`. A violation that names no line, such as "history is not linearizable", gets a dashed chip marked `[not localized]` and no highlights. Because `checker.Check` reports strings, the viewer parses their format to find the lines; the localizers are one table (`rules` in viewer.go); `TestEveryViolationFormatLocalized` reads the violation formats out of `checker/checker.go` and fails when one has no rule or no "checks run" entry, and `TestEveryCheckerClass` requires a hit of every class and checks that the viewer shows exactly as many hits as `checker.Check` reports.
- **What ran is always stated.** Under the chips the page lists the checks that ran, the number of raft servers it assumed (the client is the node that wrote `H` lines), the checker's summary and its warnings (for example "only 2/3 servers dumped their logs", or "linearizability check timed out", which means that class was not verified). A trace with no raft events (a kv trace) reads "NOT CHECKED", never "clean". `checker.Check` can take up to its 20 s porcupine budget on a hard history, so `mangosim view` can be slow on such a trace.
- **Click to the trace line:** clicking any mark, rung, bar or band selects its line in the pane below; clicking a line centres the timeline on it. The filter box and "only lines of the selected hit" narrow the pane.
- Mouse wheel zooms, drag pans, double click resets. Deep links: `#g0` (first hit), `#g0o` (first hit, only its lines), `#l2603` (trace line 2603).

`testdata/695-log-matching.png` is the view of the #695 trace (4c8f61a guest, seed 1, sha256 `20f889157934...e7f9`, 8322 body lines) at `#g0o`; regenerate it with `screenshot.js` (needs playwright). Test `TestTrace695` checks the real trace when `MANGOSIM_TRACE_695=t.txt` is set.
