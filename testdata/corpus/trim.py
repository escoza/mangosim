#!/usr/bin/env python3
"""trim.py: cut one recorded seed out of a record.sh result into a corpus run dir.

  python3 -I testdata/corpus/trim.py RAWDIR KIND FAMILY NAME SEED

RAWDIR is the extracted raw.b64 of record.sh (out/raft/<digest>/<a>-<b>-<id>/... for a mangosim target, log and summary.jsonl for natsim,
rc = the command's real exit code), KIND is mangosim or natsim. The run dir testdata/corpus/FAMILY/NAME is a sweep12h ROOT
with one chunk that holds that seed, laid out as do_chunk (scripts/sweep12h.sh) writes it, so scripts/sweep12h.sh --report
and scripts/sweep_preflight.sh's analyse() read it as it is:

  config                          KIND=..., CHUNK=1 (synthesized: what the report reads of a root's config)
  chunks/0/DONE                   rc=<real rc> wall=0s seeds=S:S (synthesized: wall is 0, seeds is the one kept)
  chunks/0/RC2                    only as do_chunk writes it: mangosim rc 2, or a natsim log with an ' ERROR ' line
  chunks/0/out/raft/<digest>/S-S-<id>/{summary.jsonl,shard.json,fail/S/faults.json}     (mangosim)
  chunks/0/log                    the seed's natsim line(s) and the run's TOTAL line, verbatim     (natsim)
  chunks/0/out/summary.jsonl      the seed's driver record, verbatim (the line the sweep readers read)  (natsim)

Not kept: the mangosim log and `line` (the readers read neither). shard.json is the one edited file, and keeps what the
whole recorded run had in it: seed_from, seed_to, runs, shard, bad_seeds, error_seeds and inconclusive_seeds name the one
kept seed, but the coverage and wall_seconds are those of the whole run. EXPECT is written by hand and kept as it is
when this script runs again (only config and chunks are rewritten).
"""
import glob, json, os, re, shutil, sys, tarfile

raw, kind, family, name, seed = sys.argv[1:6]
seed = int(seed)
dest = os.path.join(os.path.dirname(os.path.abspath(__file__)), family, name)
raw_rc = int(open(os.path.join(raw, "rc")).read().strip())  # fail closed: no rc file, no trim
rc = raw_rc
if os.path.exists(os.path.join(raw, "out.tar")) and not os.path.isdir(os.path.join(raw, "raft")) and not os.path.isfile(os.path.join(raw, "summary.jsonl")):
    with tarfile.open(os.path.join(raw, "out.tar")) as tf:  # record.sh keeps the mangosim output (natsim: summary.jsonl) as out.tar
        for m in tf.getmembers():  # own recording, but refuse anything outside raw
            if m.name.startswith("/") or ".." in m.name.split("/"):
                sys.exit("trim: unsafe path in out.tar: " + m.name)
        tf.extractall(raw)
# Rewrite config and chunks; every other file of the run dir (EXPECT) stays.
for old in ("chunks", "config"):
    p = os.path.join(dest, old)
    if os.path.isdir(p):
        shutil.rmtree(p)
    elif os.path.exists(p):
        os.remove(p)
chunk = os.path.join(dest, "chunks", "0")
os.makedirs(chunk)
open(os.path.join(dest, "config"), "w").write("KIND=%s\nCHUNK=1\n" % kind)


def done(rc):
    open(os.path.join(chunk, "DONE"), "w").write("rc=%d wall=0s seeds=%d:%d\n" % (rc, seed, seed))


if kind == "natsim":
    lines = open(os.path.join(raw, "log"), errors="replace").read().splitlines()
    keep = [l for l in lines if re.match(r"^seed=%d( |$)" % seed, l)]
    total = [l for l in lines if l.startswith("TOTAL ")]
    if len(keep) != 1 or len(total) != 1:
        sys.exit("trim: want one line for seed %d and one TOTAL line, got %d and %d" % (seed, len(keep), len(total)))
    open(os.path.join(chunk, "log"), "w").write(keep[0] + "\n" + total[0] + "\n")
    # the seed's driver record (driver.Main's -out summary.jsonl), verbatim: the sweep readers read only this
    recs = [l for l in open(os.path.join(raw, "summary.jsonl")) if json.loads(l)["seed"] == seed]
    if len(recs) != 1:
        sys.exit("trim: seed %d has %d records in summary.jsonl" % (seed, len(recs)))
    os.makedirs(os.path.join(chunk, "out"))
    open(os.path.join(chunk, "out", "summary.jsonl"), "w").write(recs[0])
    if " ERROR " in keep[0] + "\n" + total[0]:  # do_chunk: grep -q ' ERROR ' log
        open(os.path.join(chunk, "RC2"), "w").write("errored seeds, see log\n")
    if raw_rc not in (0, 1):  # do_chunk: a judge-host chunk is DONE at rc 0 or 1 (a seed not clean is a result)
        sys.exit("trim: natsim rc %d: do_chunk would not write DONE" % raw_rc)
    done(raw_rc)
    sys.exit(0)

(sj,) = glob.glob(os.path.join(raw, "raft", "*", "*", "summary.jsonl"))
sd = os.path.dirname(sj)
recs = [l for l in open(sj) if l.strip() and json.loads(l)["seed"] == seed]
if len(recs) != 1:
    sys.exit("trim: seed %d has %d records" % (seed, len(recs)))
rec = json.loads(recs[0])
nrec = len([l for l in open(sj) if l.strip()])
if nrec > 1:
    # The raw rc is the whole run's (2 if ANY seed errored or was inconclusive): the one kept seed gets its own.
    rc = 2 if rec.get("error") or rec.get("inconclusive") else 0
    if raw_rc not in (0, 2) or (raw_rc == 0 and rc == 2):
        sys.exit("trim: raw rc %d does not fit seed %d (rc %d)" % (raw_rc, seed, rc))
if rc not in (0, 2):  # do_chunk keeps a chunk only for rc 0 or (with a shard.json) rc 2
    sys.exit("trim: rc %d: do_chunk would not write DONE" % rc)
done(rc)
if rc == 2:  # a seed errored or was inconclusive; the shard is kept and flagged
    open(os.path.join(chunk, "RC2"), "w").write("rc=2: errored or inconclusive seeds, see log\n")
shard = json.load(open(os.path.join(sd, "shard.json")))
digest = os.path.basename(os.path.dirname(sd))
rid = shard["run_id"]
out = os.path.join(chunk, "out", "raft", digest, "%d-%d-%s" % (seed, seed, rid))
if nrec == 1:  # a one-seed raw run is already the chunk: its shard.json is kept as it is
    out = os.path.join(chunk, "out", "raft", digest, os.path.basename(sd))
os.makedirs(out)
open(os.path.join(out, "summary.jsonl"), "w").write(recs[0])
bad = bool(rec.get("violations")) or (not rec.get("ok", False) and not rec.get("inconclusive") and not rec.get("error"))
if nrec > 1:
    shard.update(shard=os.path.basename(out), seed_from=seed, seed_to=seed, runs=1,
                 bad_seeds=[seed] if bad else [], error_seeds=[seed] if rec.get("error") else [],
                 inconclusive_seeds=[seed] if rec.get("inconclusive") else [])
json.dump(shard, open(os.path.join(out, "shard.json"), "w"), indent=2)
open(os.path.join(out, "shard.json"), "a").write("\n")
fj = os.path.join(sd, "fail", str(seed), "faults.json")
if os.path.exists(fj):
    os.makedirs(os.path.join(out, "fail", str(seed)))
    shutil.copy(fj, os.path.join(out, "fail", str(seed), "faults.json"))
