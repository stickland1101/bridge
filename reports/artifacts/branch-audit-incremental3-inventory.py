#!/usr/bin/env python3
"""Incremental branch inventory for bridge.

Inputs (all local, no network):
  ledger-6330.tsv   full snapshot ledger (grade branch tip evidence)
  delta-6357.tsv    incremental-1 deltas
  delta-6357b.tsv   incremental-2 deltas
  lsremote-N.txt     git ls-remote --heads origin snapshot (tab sha ref)

Outputs:
  recon.tsv         reconstructed pre-incremental3 state
  current.tsv       current snapshot with class + ancestry evidence
  summary.txt       counts
"""
import subprocess, sys, os

D = os.path.dirname(os.path.abspath(__file__))
REPO = sys.argv[1] if len(sys.argv) > 1 else "/work/bridge-audit3-0918"
LS = sys.argv[2] if len(sys.argv) > 2 else os.path.join(D, "lsremote-1.txt")

def rd(name):
    with open(os.path.join(D, name), encoding="utf-8") as f:
        return [l.rstrip("\n") for l in f if l.strip()]

def short(s):
    return s[:12] if s else "-"

# state: branch -> dict(klass, tip, note)
state = {}
for i, line in enumerate(rd("ledger-6330.tsv")):
    if i == 0:
        continue
    grade, branch, tip, evidence = (line.split("\t") + ["", "", ""])[:4]
    if grade == "确已合":
        k = "merged"
    elif grade == "保护":
        k = "protected"
    else:
        k = "unknown"
    state[branch] = dict(klass=k, tip=tip, note="6330:" + grade)

def setrow(branch, klass, tip, note):
    state[branch] = dict(klass=klass, tip=tip, note=note)

for i, line in enumerate(rd("delta-6357.tsv")):
    if i == 0:
        continue
    cat, branch, base, cur, detail = (line.split("\t") + ["", "", "", "", ""])[:5]
    if cat == "已消失":
        state.pop(branch, None)
    elif cat == "新支":
        if "已合未删" in detail:
            k = "merged"
        elif "报告已入账" in detail:
            k = "report"
        elif "冲突" in detail:
            k = "conflict"
        elif "未合有价值" in detail:
            k = "valuable"
        elif "被取代" in detail:
            k = "superseded"
        elif "保护" in detail:
            k = "protected"
        else:
            k = "unknown"
        setrow(branch, k, cur, "6357:new:" + detail[:60])
    elif cat == "tip变化":
        k = "merged" if "已合未删" in detail else "unknown"
        setrow(branch, k, cur, "6357:tip:" + detail[:60])
    elif "已合" in cat:
        setrow(branch, "merged", cur, "6357:" + cat)

for i, line in enumerate(rd("delta-6357b.tsv")):
    if i == 0:
        continue
    cat, branch, base, cur, detail = (line.split("\t") + ["", "", "", "", ""])[:5]
    if cat == "保护在飞":
        k = "protected"
    elif cat == "报告已入账":
        k = "report"
    elif cat.startswith("保护"):
        k = "protected"
    elif cat == "未明保留":
        k = "unknown"
    else:
        k = "unknown"
    setrow(branch, k, cur, "6357b:" + cat + ":" + detail[:50])

# write reconstruction
recon = []
for b in sorted(state):
    s = state[b]
    recon.append(f"{s['klass']}\t{b}\t{s['tip']}\t{s['note']}")
with open(os.path.join(D, "recon.tsv"), "w", encoding="utf-8") as f:
    f.write("class\tbranch\ttip\tnote\n" + "\n".join(recon) + "\n")

# current snapshot
cur = {}
for line in rd(os.path.basename(LS)):
    sha, ref = line.split("\t")
    cur[ref[len("refs/heads/"):]] = sha

def git(*args):
    p = subprocess.run(["git", "-C", REPO] + list(args), capture_output=True, text=True)
    return p.returncode, p.stdout.strip(), p.stderr.strip()

def obj_type(sha):
    rc, out, _ = git("cat-file", "-t", sha)
    return out if rc == 0 else None

def subject(sha):
    rc, out, _ = git("log", "-1", "--format=%s", sha)
    return out if rc == 0 else ""

def is_anc(sha, ref):
    rc, _, _ = git("merge-base", "--is-ancestor", sha, ref)
    return rc  # 0 ancestor, 1 not, 128/other error

rc, out, _ = git("rev-list", "origin/beta")
beta_set = set(out.split()) if rc == 0 else set()
rc, out, _ = git("rev-list", "origin/main")
main_set = set(out.split()) if rc == 0 else set()

rows = []
counts = {}
for b in sorted(cur):
    tip = cur[b]
    prev = state.get(b)
    ptip = prev["tip"] if prev else None
    pklass = prev["klass"] if prev else None
    changed = (ptip != tip)
    has = obj_type(tip) is not None
    rb = rm = None
    if has:
        rb = 0 if tip in beta_set else 1
        rm = 0 if tip in main_set else 1
    prov_merged = has and (rb == 0 or rm == 0)
    if b in ("main", "beta"):
        k = "protected"
        why = "long-lived"
    elif prev and pklass == "protected":
        k = "protected"
        why = "carried in-flight" + ("" if not changed else " (tip changed)")
    elif prov_merged:
        k = "merged"
        why = ("beta" if rb == 0 else "") + ("+main" if rm == 0 else "")
    elif prev and pklass == "merged" and not changed:
        k = "merged-carried"
        why = "prior ledger proved merged; no local object to re-verify" if not has else "prior merged but ancestry check rc=%s/%s" % (rb, rm)
    elif prev and pklass == "report" and not changed:
        k = "report"
        why = "carried report"
    elif prev and not changed and pklass in ("unknown", "valuable", "conflict", "superseded"):
        k = pklass
        why = "carried " + pklass
    elif prev and pklass == "report" and changed:
        k = "unknown"
        why = "report tip changed; needs recheck"
    else:
        subj = subject(tip) if has else ""
        if subj.startswith("docs(report)"):
            k = "valuable-report"
            why = "unmerged report commit: " + subj[:70]
        else:
            k = "unknown"
            why = ("new" if not prev else "changed from " + str(pklass)) + (("; subj=" + subj[:50]) if subj else "")
    if not has:
        why += "; no local object"
    elif rb not in (0, 1):
        why += "; beta check rc=%s" % rb
    rows.append((k, b, tip, prev["tip"] if prev else "-", why))
    counts[k] = counts.get(k, 0) + 1

with open(os.path.join(D, "current.tsv"), "w", encoding="utf-8") as f:
    f.write("class\tbranch\tcurrent_tip\tprior_tip\twhy\n")
    for r in rows:
        f.write("\t".join(r) + "\n")

# change set vs reconstruction
added = [b for b in cur if b not in state]
removed = [b for b in state if b not in cur]
tipchg = [b for b in cur if b in state and state[b]["tip"] != cur[b]]
with open(os.path.join(D, "summary.txt"), "w", encoding="utf-8") as f:
    f.write(f"heads\t{len(cur)}\n")
    for k in sorted(counts):
        f.write(f"class_{k}\t{counts[k]}\n")
    f.write(f"added\t{len(added)}\n")
    f.write(f"removed\t{len(removed)}\n")
    f.write(f"tip_changed\t{len(tipchg)}\n")
    f.write("added_list\t" + ",".join(added) + "\n")
    f.write("removed_list\t" + ",".join(removed) + "\n")
    f.write("tipchanged_list\t" + ",".join(tipchg) + "\n")
print(open(os.path.join(D, "summary.txt"), encoding="utf-8").read(), end="")
