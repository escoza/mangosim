# CLASSLIB_PY: the failure classes of a chunk and of a root. The driver runs it for a chunk's `classes` file and the
# saturation stop (python3 -I -c "$CLASSLIB_PY"$'\nmain()' chunk|saturation ...) and --report exec()s it, so all
# three read a record the same way. A class is the violation kind (the text before the first colon). Every reader
# fails closed: a line or record it cannot read raises, and the caller treats that as an error, never as "no class".
import glob, json, os, re, sys

# The judge-host KINDs (the shell DRIVERS above): their chunks are read from the log, not from summary.jsonl.
DRIVERS = ("natsim", "paxisim")

# natsim per-seed line: "seed=N trace_sha256=.. faults=a,b ... fatal=0: <verdict>"; under -wl the mode fields follow fatal=N
# ("fatal=0 mode=stepdown,wq stepdowns=4 noacks=0 naks=0 purged=true: <verdict>", check.Summary); paxisim's
# summary ends "... end=<t>: <verdict>" instead (its check Summary, no fatal=). Keep the seedRE of
# paxisim (cmd/paxisim/main_test.go) in step with this.
NATS_SEED = re.compile(r"^seed=(\d+) .*? faults=(\S*) .*? (?:fatal=\d+(?: \w+=\S+)*|end=\S+): (.*)$")
# natsim class lines: `CLASS "kind" x3 [1 2 3]` or `CLASS "kind" x12 (first [1 2 .. 10])`; WCLASS = a warning class
# (an inconclusive seed). The seed list holds the first 10 seeds in completion order, not sorted.
NATS_CLASS = re.compile(r'^(W?)CLASS ("(?:[^"\\]|\\.)*") x(\d+) (?:\(first )?\[([0-9 ]*)\]\)?$')

def seed_line(ln):
    """The NATS_SEED match of a per-seed line, or None for a line that is no seed line. A seed line (`seed=N trace_sha256=..`)
    the pattern cannot read raises: it must never be dropped from the counts (a new Summary field would drop them all)."""
    m = NATS_SEED.match(ln)
    if not m and re.match(r"seed=\d+ trace_sha256=", ln):
        raise ValueError("unreadable seed line: " + ln[:100])
    return m

DRIVER_ERR = re.compile(r"^seed=(\d+) ERROR (.*)$")

def driver_verdict(ln, kind):
    """The verdict of one judge-host log line: None for a line that is no seed line (an unreadable seed line raises, as
    seed_line), else (seed, verdict, detail). --report and --ab both read a seed through this, so they agree seed by seed.
      "errored"       detail = the error text (a seed=N ERROR line: no verdict);
      "vacuous"       detail = why: an ok line whose workload guard (natsim attempts=N, the others ops=N) is 0 or missing.
                      No workload ran, so it is errored too, never clean (adapters/nats/check says ok for an empty workload);
      "ok"            detail = None;
      "inconclusive"  detail = the verdict text (INCONCLUSIVE: a check could not decide; neither clean nor bad);
      "harness"       detail = the verdict text (HARNESS-ERROR: the run was judged, but the harness spoiled it, e.g. a
                      restart that failed on an injected disk-full window; no verdict on the target, neither clean nor
                      bad). Unlike "errored" there is a seed line. A host that lists seeds the raftsim way (BAD seed=/
                      ERRORED seed=, read by pilot-a2/check.py) prints it `ERRORED seed=N harness: <reason>`, which
                      check.py excludes from attribution as errored (its self-test pins that line);
      "bad"           detail = (fault kinds key, [violation kinds], recognised). A verdict that is none of the above is
                      bad, its kind the text before the first colon and recognised False: it is never dropped (fails closed)."""
    ln = ln.rstrip("\n")
    m = DRIVER_ERR.match(ln)
    if m:
        return int(m.group(1)), "errored", m.group(2)
    m = seed_line(ln)
    if not m:
        return None
    seed, verdict = int(m.group(1)), m.group(3)
    if verdict == "ok":
        fld = "attempts" if kind == "natsim" else "ops"
        am = re.search(r" %s=(\d+) " % fld, ln)
        if not am or am.group(1) == "0":
            return seed, "vacuous", "vacuous: %s line ok with %s (no workload ran)" % (
                kind, "%s=0" % fld if am else "no %s= field" % fld)
        return seed, "ok", None
    if verdict.startswith("HARNESS-ERROR:"):
        return seed, "harness", verdict
    if verdict.startswith("INCONCLUSIVE"):
        return seed, "inconclusive", verdict
    fk = "+".join(sorted(m.group(2).split(","))) or "none"
    vm = re.match(r"\d+ violation\(s\): (.*)$", verdict)
    if vm:
        return seed, "bad", (fk, [k.strip() for k in vm.group(1).split(", ") if k.strip()], True)
    return seed, "bad", (fk, [verdict.split(":", 1)[0].strip()[:40] or "unparsed"], False)

def violations(rec):
    """(kind, text) per violation the summary shows, and the VIOLATIONS=N count (the summary lists only the first 3)."""
    s = rec.get("summary", "")
    i = s.find("VIOLATIONS=")
    if i < 0:
        return [("unparsed", s[:80])], 0
    m = re.match(r"VIOLATIONS=(\d+)", s[i:])
    n = int(m.group(1)) if m else 0
    rest = s[i:].split(": ", 1)
    if len(rest) < 2:
        return [("unparsed", s[i:i + 80])], n
    out = []
    for v in rest[1].split(" | "):
        out.append((v.split(":", 1)[0].strip(), v))
    return out, n

def mangosim_bad(rec):
    """A summary.jsonl row that is a violation: not errored, not inconclusive-only or harness-error-only (shard.Record
    harness_error, a judged run the harness spoiled), not clean (as --report counts it). A violation wins over both."""
    if rec.get("error"):
        return False
    nviol = rec.get("violations", 0)
    if nviol == 0 and (rec.get("inconclusive") or rec.get("harness_error")):
        return False
    return not (rec.get("ok", True) and not nviol)

def chunk_classes(d, kind):
    """{class: [seeds, first seed]} of one chunk dir. A warning class (natsim WCLASS) is "~<class>"."""
    cl = {}
    def add(name, n, first):
        c = cl.setdefault(name, [0, first])
        c[0] += n
        c[1] = min(c[1], first)
    if kind in DRIVERS:
        per_seed, have_class = {}, False
        for ln in open(os.path.join(d, "log"), errors="replace"):
            ln = ln.rstrip("\n")
            if ln.startswith(("CLASS ", "WCLASS ")):
                m = NATS_CLASS.match(ln)
                if not m or not m.group(4).split():
                    raise ValueError("unreadable class line: " + ln[:100])
                try:
                    name = json.loads(m.group(2))
                except ValueError:  # a Go %q escape that JSON lacks (\x..)
                    name = m.group(2)[1:-1]
                have_class = have_class or not m.group(1)
                add(("~" if m.group(1) else "") + name, int(m.group(3)), min(int(s) for s in m.group(4).split()))
                continue
            if re.match(r"seed=\d+ ERROR ", ln):  # an errored seed (vacuous, timed out) is no bug class, whatever its text says
                continue
            m = seed_line(ln)
            vm = m and re.match(r"\d+ violation\(s\): (.*)$", m.group(3))
            if vm:
                for k in {k.strip() for k in vm.group(1).split(", ") if k.strip()}:
                    c = per_seed.setdefault(k, [0, int(m.group(1))])
                    c[0] += 1
                    c[1] = min(c[1], int(m.group(1)))
        if not have_class:  # a log without CLASS lines (an older natsim): the per-seed lines say the same
            for k, (n, f) in per_seed.items():
                add(k, n, f)
        return cl
    for sj in sorted(glob.glob(os.path.join(d, "out", "*", "*", "*", "summary.jsonl"))):
        for ln in open(sj):
            if not ln.strip():
                continue
            rec = json.loads(ln)
            if re.match(r"(wall limit|timeout):", rec.get("error") or ""):
                # a seed a wall-time bound stopped (mangosim sweep -seed-timeout; shard.WallStopPrefixes): errored, no
                # bug class, but a warning class, so a chunk of runaway seeds shows in classes={...}.
                # The match is anchored at the start of the error and requires the colon (re.match, not
                # re.search), exactly like shard.WallStopped's prefix test; sweep12h_test.sh 11a3n/11a5 pin
                # the near misses and that this alternation is the Go list.
                add("~wall limit", 1, rec["seed"])
                continue
            # Only memberlist reads its classes and warning classes from the record's own fields: its summary's
            # "N violation(s): c, c" shape has no VIOLATIONS= list for violations(). Every other mangosim target
            # reads exactly as before memberlist joined the registry (the r1 oracle row in sweep_lib_test.sh
            # pins this against main's reader): the summary's VIOLATIONS= parse, no ~ classes.
            if rec.get("target") == "memberlist":
                if not mangosim_bad(rec):
                    # a warning class is ~, as the memberlist judge host's WCLASS line was: a warning is no
                    # bug class (saturation skips a ~ class), but the report names it.
                    for k in rec.get("inconclusive") or []:
                        add("~" + k, 1, rec["seed"])
                    continue
                # the record's classes field, the summary parse only for a record without it (visible, as
                # violations() calls anything it cannot list "unparsed").
                for k in set(rec.get("classes") or [c for c, _ in violations(rec)[0]]):
                    add(k, 1, rec["seed"])
                continue
            # nsq (targets/nsq, refactor step 6-b) reads as the nsqsim judge host's Tally lines did: a known seed
            # adds no class (the driver printed it as a KNOWN line, never CLASS), a bad seed its classes field
            # (the summary parse only for a record without it, visible as "unparsed"), a warning class is ~.
            if rec.get("target") == "nsq":
                if not mangosim_bad(rec):
                    for k in rec.get("inconclusive") or []:
                        add("~" + k, 1, rec["seed"])
                    continue
                if rec.get("known"):
                    continue
                for k in set(rec.get("classes") or [c for c, _ in violations(rec)[0]]):
                    add(k, 1, rec["seed"])
                continue
            if not mangosim_bad(rec):
                continue
            for k in {k for k, _ in violations(rec)[0]}:
                add(k, 1, rec["seed"])
    return cl

def read_classes(path):
    cl = {}
    for ln in open(path):
        f = ln.rstrip("\n").split("\t")
        if len(f) != 3:
            raise ValueError("%s: bad line %r" % (path, ln[:80]))
        cl[f[0]] = [int(f[1]), int(f[2])]
    return cl

def root_classes(root, kind):
    """(table, spans) of the finished chunks: table {class: [seeds, first seed]}, spans [(a, b)] seed ranges.
    A chunk's `classes` file is used when there is one; a root from before it existed is read from the records."""
    table, spans = {}, []
    # numeric chunk order (text order puts chunks/10 before chunks/2); a non-numeric dir name raises
    for done in sorted(glob.glob(os.path.join(root, "chunks", "*", "DONE")), key=lambda p: int(os.path.basename(os.path.dirname(p)))):
        d = os.path.dirname(done)
        m = re.search(r"seeds=(\d+):(\d+)", open(done).read())
        if not m:
            raise ValueError("%s: no seeds=A:B" % done)
        spans.append((int(m.group(1)), int(m.group(2))))
        p = os.path.join(d, "classes")
        for name, (n, f) in (read_classes(p) if os.path.exists(p) else chunk_classes(d, kind)).items():
            c = table.setdefault(name, [0, f])
            c[0] += n
            c[1] = min(c[1], f)
    return table, spans

def saturation(root, kind, limit):
    """The stop message when `limit` finished seeds lie above the seed where the newest hard class first appeared (and
    a hard class exists), else "". Warning classes ("~...", natsim WCLASS: inconclusive seeds) are named in the
    message but neither start nor reset the count, as mangosim inconclusive seeds are never classes. Order-independent,
    so chunks that finish out of order give the same answer."""
    if limit <= 0:
        return ""
    table, spans = root_classes(root, kind)
    hard = [f for c, (_, f) in table.items() if not c.startswith("~")]
    if not hard:
        return ""
    newest = max(hard)
    after = sum(max(0, b - max(a - 1, newest)) for a, b in spans)
    if after < limit:
        return ""
    names = ", ".join("%s@%d" % (c, table[c][1]) for c in sorted(table, key=lambda c: (table[c][1], c)))
    return "saturated: no new class in %d seeds (classes: %s)" % (after, names)

def main():
    a = sys.argv[1:]
    if len(a) == 3 and a[0] == "chunk":  # chunk KIND DIR: the classes file, class<TAB>seeds<TAB>first seed
        for name, (n, f) in sorted(chunk_classes(a[2], a[1]).items()):
            print("%s\t%d\t%d" % (name.replace("\t", " ").replace("\n", " "), n, f))
    elif len(a) == 4 and a[0] == "saturation":  # saturation ROOT KIND LIMIT
        msg = saturation(a[1], a[2], int(a[3]))
        if msg:
            print(msg)
    else:
        sys.exit("classlib: usage: chunk KIND DIR | saturation ROOT KIND LIMIT")
