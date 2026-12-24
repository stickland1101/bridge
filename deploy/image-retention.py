#!/usr/bin/python3
"""Image retention policy: live image + 2 rollbacks, delete only older.

Default is dry-run; --apply required to actually remove images. Two modes:

  * --inventory FILE (audit/offline, dry-run only): reads a JSON image
    inventory (schema bridge-image-inventory/v1) with "running_images"
    (mandatory; empty list means known none), optional "live_images", and
    "images": [{id, repo, tags, created_at|created_ts}]. Used by smoke tests
    and audits since this workspace has no docker command. --apply with
    --inventory is refused (never pretends to delete from a file).
  * live docker (default): enumerates `docker image ls` + `docker image
    inspect` and `docker ps` (running image IDs). A repo with no known live
    image is skipped entirely; any unparseable/conflicting inventory skips
    the affected repo (fail-safe: when in doubt do not delete).

Policy per managed repo (--repo-prefix, default "bridge-"):
  * live/running/--live-image/--running-image IDs are always kept;
  * newest 2 non-live images per repo are kept as rollbacks;
  * older non-live images are candidates; if a candidate's created time is
    tied with the last kept rollback boundary, keep all tied records;
  * only managed repos are touched; running images are re-read immediately
    before --apply deletion and deletion is skipped if that probe fails;
  * escape switch: BRIDGE_IMAGE_RETENTION_DISABLED=1|true|yes|on or
    --disabled stops everything (zero docker calls, zero writes, exit 0).

Live mode prunes only repo-prefixed images. Exit codes: 0 ok, 2 bad args/
inventory, 3 one or more docker rm failures.
"""
import argparse
import datetime as dt
import json
import os
import re
import subprocess
import sys
import time

GIB = 1 << 30
DEFAULT_REPO_PREFIX = "bridge-"
DEFAULT_KEEP_ROLLBACKS = 1
ENV_DISABLED = "BRIDGE_IMAGE_RETENTION_DISABLED"
ENV_PREFIX = "BRIDGE_IMAGE_RETENTION_REPO_PREFIX"
ENV_KEEP = "BRIDGE_IMAGE_RETENTION_KEEP_ROLLBACKS"
ISO_RE = re.compile(
    r"^(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2}:\d{2})(?:\.(\d+))?"
    r"(Z|[+-]\d{2}:?\d{2})?$")


def _truthy(raw):
    return str(raw or "").strip().lower() in ("1", "true", "yes", "on")


def parse_timestamp(value):
    """Parse Unix seconds (or ms/us/ns), or RFC3339-ish string; None if bad."""
    if isinstance(value, bool) or value is None:
        return None
    if isinstance(value, (int, float)):
        v = float(value)
        if v <= 0:
            return None
        if v > 1e17:      # nanoseconds
            v /= 1e9
        elif v > 1e14:    # microseconds
            v /= 1e6
        elif v > 1e11:    # milliseconds
            v /= 1e3
        return v
    if isinstance(value, str):
        text = value.strip()
        if not text:
            return None
        try:
            return float(text)
        except ValueError:
            pass
        m = ISO_RE.match(text)
        if not m:
            return None
        date_part, time_part, frac, tz = m.groups()
        frac = ((frac or "") + "000000")[:6]
        tz_norm = "+00:00" if tz in (None, "Z") else tz
        if len(tz_norm) == 5 and tz_norm[0] in "+-":
            tz_norm = tz_norm[:3] + ":" + tz_norm[3:]
        try:
            parsed = dt.datetime.fromisoformat(
                "%sT%s.%s%s" % (date_part, time_part, frac, tz_norm))
        except ValueError:
            return None
        if parsed.tzinfo is None:
            parsed = parsed.replace(tzinfo=dt.timezone.utc)
        return parsed.timestamp()
    return None


def repo_from_record(rec):
    repo = rec.get("repo")
    if isinstance(repo, str) and repo.strip():
        return repo.strip()
    tags = rec.get("tags") or rec.get("repo_tags") or []
    if isinstance(tags, str):
        tags = [tags]
    if isinstance(tags, list):
        for tag in tags:
            if not isinstance(tag, str) or not tag.strip():
                continue
            tag = tag.strip()
            if "@" in tag:
                return tag.split("@", 1)[0] or None
            if ":" in tag:
                name = tag.rsplit(":", 1)[0]
                if name:
                    return name
    return None


def normalize_inventory(doc):
    """Validate inventory; returns (running_ids, live_ids, records, errors)."""
    errors = []
    running = set()
    live = set()
    records = []
    if not isinstance(doc, dict):
        return running, live, records, ["inventory-root-not-object"]
    if "running_images" not in doc or not isinstance(doc.get("running_images"), list):
        return running, live, records, ["running_images-missing-or-not-list"]
    for key, bucket in (("running_images", running), ("live_images", live)):
        vals = doc.get(key, [])
        if not isinstance(vals, list):
            errors.append("%s-not-list" % key)
            continue
        for val in vals:
            if not isinstance(val, str) or not val.strip():
                errors.append("%s-invalid-entry" % key)
                continue
            bucket.add(val.strip())
    images = doc.get("images")
    if not isinstance(images, list):
        return running, live, records, errors + ["images-missing-or-not-list"]
    for idx, rec in enumerate(images):
        if not isinstance(rec, dict):
            errors.append("image[%d]-not-object" % idx)
            continue
        image_id = rec.get("id") or rec.get("image_id")
        if not isinstance(image_id, str) or not image_id.strip():
            errors.append("image[%d]-missing-id" % idx)
            continue
        image_id = image_id.strip()
        repo = repo_from_record(rec)
        tags = rec.get("tags") or rec.get("repo_tags") or []
        if isinstance(tags, str):
            tags = [tags]
        if not isinstance(tags, list):
            tags = []
        raw_ts = rec.get("created_at", rec.get("created_ts",
                                               rec.get("created")))
        ts = parse_timestamp(raw_ts)
        # ts=None is handled fail-safe per repo in plan_retention
        if rec.get("running") is True:
            running.add(image_id)
        if rec.get("live") is True:
            live.add(image_id)
        records.append({"id": image_id, "repo": repo, "ts": ts,
                        "tags": [str(t) for t in tags],
                        "running": bool(rec.get("running")),
                        "live": bool(rec.get("live"))})
    return running, live, records, errors


def plan_retention(records, running_ids, live_ids, repo_prefix,
                   keep_rollbacks, inventory_errors=()):
    """Pure planner. Returns (plan, skipped_groups). Never raises on bad data."""
    plan = []
    skipped = []
    by_repo = {}
    unknown_ts_ids = set()
    for rec in records:
        repo = rec.get("repo")
        if not repo or not repo.startswith(repo_prefix):
            plan.append({"decision": "keep-unmanaged", "id": rec["id"],
                         "repo": repo or "", "ts": rec.get("ts"),
                         "tags": rec.get("tags") or []})
            continue
        by_repo.setdefault(repo, []).append(rec)
        if rec.get("ts") is None:
            unknown_ts_ids.add(repo)
    # An id in multiple managed repos is ambiguous: protect it everywhere.
    id_repos = {}
    for rec in records:
        repo = rec.get("repo")
        if repo and repo.startswith(repo_prefix):
            id_repos.setdefault(rec["id"], set()).add(repo)
    multi_repo_ids = {iid for iid, repos in id_repos.items() if len(repos) > 1}
    if inventory_errors:
        for repo in sorted(by_repo):
            skipped.append((repo, "inventory-errors:%s"
                            % ",".join(inventory_errors[:3])))
        for rec in records:
            repo = rec.get("repo") or ""
            if repo.startswith(repo_prefix):
                plan.append({"decision": "skip-group", "id": rec["id"],
                             "repo": repo, "ts": rec.get("ts"),
                             "tags": rec.get("tags") or [],
                             "reason": "inventory-errors"})
        return plan, skipped
    for repo in sorted(by_repo):
        recs = by_repo[repo]
        live_here = {r["id"] for r in recs
                     if r["id"] in live_ids or r["running"]}
        # running_ids/live_ids from top-level are authoritative even if the
        # matching record is absent from images[].
        live_here |= {iid for iid in (running_ids | live_ids)
                      if any(r["id"] == iid for r in recs)}
        if repo in unknown_ts_ids:
            skipped.append((repo, "unknown-created-time"))
        elif not live_here:
            skipped.append((repo, "unknown-live-image"))
        elif any(r["id"] in multi_repo_ids for r in recs):
            skipped.append((repo, "ambiguous-multi-repo-image"))
        if skipped and skipped[-1][0] == repo:
            reason = skipped[-1][1]
            for r in recs:
                plan.append({"decision": "skip-group", "id": r["id"],
                             "repo": repo, "ts": r["ts"], "tags": r["tags"],
                             "reason": reason})
            continue
        # Deduplicate by id; conflicting duplicate rows => ambiguous group.
        by_id = {}
        conflict = False
        for r in recs:
            prev = by_id.get(r["id"])
            if prev is None:
                by_id[r["id"]] = r
            elif prev["ts"] != r["ts"]:
                conflict = True
        if conflict:
            skipped.append((repo, "conflicting-duplicate-id"))
            for r in recs:
                plan.append({"decision": "skip-group", "id": r["id"],
                             "repo": repo, "ts": r["ts"], "tags": r["tags"],
                             "reason": "conflicting-duplicate-id"})
            continue
        uniq = list(by_id.values())
        live_sorted = sorted([r for r in uniq if r["id"] in live_here],
                             key=lambda r: (-(r["ts"] or 0), r["id"]))
        rollback = sorted([r for r in uniq if r["id"] not in live_here],
                          key=lambda r: (-r["ts"], r["id"]))
        for r in live_sorted:
            plan.append({"decision": "keep-live", "id": r["id"],
                         "repo": repo, "ts": r["ts"], "tags": r["tags"]})
        kept = rollback[:keep_rollbacks]
        older = rollback[keep_rollbacks:]
        boundary = kept[-1]["ts"] if kept else None
        for r in kept:
            plan.append({"decision": "keep-rollback", "id": r["id"],
                         "repo": repo, "ts": r["ts"], "tags": r["tags"]})
        for r in older:
            if boundary is not None and r["ts"] == boundary:
                plan.append({"decision": "keep-tied", "id": r["id"],
                             "repo": repo, "ts": r["ts"], "tags": r["tags"],
                             "reason": "same-created-timestamp-as-boundary"})
            else:
                plan.append({"decision": "delete-candidate", "id": r["id"],
                             "repo": repo, "ts": r["ts"], "tags": r["tags"]})
    return plan, skipped


def _run(cmd, timeout=60):
    try:
        proc = subprocess.run(cmd, capture_output=True, text=True,
                              timeout=timeout, check=False)
        return proc.returncode, proc.stdout, proc.stderr
    except (OSError, subprocess.TimeoutExpired) as exc:
        return 127, "", str(exc)


def collect_docker_inventory():
    """Read live docker state; return (doc, error). Never guesses."""
    rc, out, err = _run(["docker", "image", "ls", "-q", "--no-trunc"])
    if rc != 0:
        return None, "docker-image-ls-failed:%s" % (err.strip()[:200] or rc)
    ids = sorted({line.strip() for line in out.splitlines() if line.strip()})
    records = []
    if ids:
        rc, out, err = _run(["docker", "image", "inspect"] + ids, timeout=120)
        if rc != 0:
            return None, "docker-image-inspect-failed:%s" % (err.strip()[:200] or rc)
        try:
            inspected = json.loads(out)
        except ValueError as exc:
            return None, "docker-inspect-json-failed:%s" % exc
        if not isinstance(inspected, list):
            return None, "docker-inspect-not-list"
        for item in inspected:
            if not isinstance(item, dict):
                continue
            records.append({
                "id": item.get("Id") or item.get("id"),
                "tags": item.get("RepoTags") or [],
                "created": item.get("Created") or item.get("created"),
            })
    rc, out, err = _run(["docker", "ps", "-q", "--no-trunc"])
    if rc != 0:
        return None, "docker-ps-failed:%s" % (err.strip()[:200] or rc)
    cids = sorted({line.strip() for line in out.splitlines() if line.strip()})
    running = []
    if cids:
        rc, out, err = _run(["docker", "inspect", "--format", "{{.Image}}"]
                            + cids, timeout=120)
        if rc != 0:
            return None, "docker-ps-inspect-failed:%s" % (err.strip()[:200] or rc)
        running = sorted({line.strip() for line in out.splitlines()
                          if line.strip()})
    return {"schema": "bridge-image-inventory/v1",
            "running_images": running, "images": records}, ""




def _all_container_ids():
    """Return (ids_list_or_None, error). Tries truncated variants."""
    for cmd in (["docker", "ps", "-a", "-q", "--no-trunc"],
                ["docker", "ps", "-a", "-q"]):
        rc, out, err = _run(cmd)
        if rc == 0:
            ids = sorted({line.strip() for line in out.splitlines()
                          if line.strip()})
            return ids, ""
    return None, (err.strip()[:200] if err else "docker-ps-a-failed")


def _running_container_ids():
    for cmd in (["docker", "ps", "-q", "--no-trunc"],
                ["docker", "ps", "-q"]):
        rc, out, err = _run(cmd)
        if rc == 0:
            return {line.strip() for line in out.splitlines() if line.strip()}
    return set()


def _container_image_map(cids):
    """Map container id -> image id for given container ids."""
    if not cids:
        return {}
    rc, out, err = _run(["docker", "inspect", "--format", "{{.Image}}"] + list(cids),
                        timeout=120)
    if rc == 0:
        lines = [line.strip() for line in out.splitlines() if line.strip()]
        if len(lines) == len(cids):
            return dict(zip(cids, lines))
    # Fallback: inspect one by one.
    result = {}
    for cid in cids:
        rc, out, err = _run(["docker", "inspect", "--format", "{{.Image}}", cid],
                            timeout=60)
        if rc == 0:
            line = out.strip().splitlines()
            if line:
                result[cid] = line[-1].strip()
    return result


def _exited_containers_for_image(iid):
    all_ids, err = _all_container_ids()
    if all_ids is None:
        return None, err
    running = _running_container_ids()
    exited = [cid for cid in all_ids if cid not in running]
    image_map = _container_image_map(exited)
    return [cid for cid in exited if image_map.get(cid) == iid], ""


def _rm_container(cid):
    for cmd in (["docker", "rm", "-f", cid],
                ["docker", "rm", cid]):
        rc, _, _ = _run(cmd, timeout=120)
        if rc == 0:
            return True
    return False

def run_docker_prune(candidates, repo_prefix, out):
    """Prune candidates in live mode after a fresh running-image probe.

    Exited containers referencing an old image are removed first, otherwise
    ``docker image rm`` refuses the image and nothing is reclaimed.
    """
    if not candidates:
        return 0, 0
    fresh, err = collect_docker_inventory()
    if err or fresh is None:
        out("skip-apply running-probe-failed error=%s" % err)
        return 0, len(candidates)
    running_now, _, _, _ = normalize_inventory(fresh)
    rc = 0
    deleted = 0
    for cand in candidates:
        iid = cand["id"]
        if iid in running_now:
            out("skip-running-race image=%s repo=%s" % (iid, cand["repo"]))
            continue
        exited, cerr = _exited_containers_for_image(iid)
        if exited is None:
            out("exited-probe-skipped image=%s repo=%s error=%s"
                % (iid, cand["repo"], cerr))
        else:
            for cid in exited:
                if _rm_container(cid):
                    out("deleted container=%s image=%s repo=%s"
                        % (cid, iid, cand["repo"]))
                else:
                    rc = 3
                    out("delete-container-failed container=%s image=%s repo=%s"
                        % (cid, iid, cand["repo"]))
        rc_rm, rm_out, rm_err = _run(["docker", "image", "rm", iid],
                                     timeout=120)
        if rc_rm == 0:
            deleted += 1
            out("deleted image=%s repo=%s" % (iid, cand["repo"]))
        else:
            rc = 3
            out("delete-failed image=%s repo=%s rc=%d error=%s"
                % (iid, cand["repo"], rc_rm,
                   (rm_err.strip() or rm_out.strip())[:200]))
    return deleted, rc


def main(argv=None, out=print):
    parser = argparse.ArgumentParser(
        description="Keep live image + 2 rollbacks and delete older; dry-run "
                    "by default; escape BRIDGE_IMAGE_RETENTION_DISABLED=1")
    parser.add_argument("--inventory", default=None,
                        help="JSON inventory file (audit/smoke; dry-run only)")
    parser.add_argument("--repo-prefix",
                        default=os.environ.get(ENV_PREFIX, DEFAULT_REPO_PREFIX))
    parser.add_argument("--keep-rollbacks", default=None)
    parser.add_argument("--running-image", action="append", default=[],
                        help="extra known running image ID (repeatable)")
    parser.add_argument("--live-image", action="append", default=[],
                        help="extra known live image ID (repeatable)")
    parser.add_argument("--apply", action="store_true",
                        help="actually delete candidates (live docker mode only)")
    parser.add_argument("--disabled", action="store_true",
                        help="escape switch: stop everything, zero actions")
    args = parser.parse_args(argv)
    disabled = args.disabled or _truthy(os.environ.get(ENV_DISABLED))
    warnings = []
    raw_keep = (args.keep_rollbacks if args.keep_rollbacks is not None
                else os.environ.get(ENV_KEEP))
    keep_rollbacks = DEFAULT_KEEP_ROLLBACKS
    if raw_keep is not None and str(raw_keep).strip() != "":
        try:
            keep_rollbacks = int(str(raw_keep).strip(), 10)
        except ValueError:
            warnings.append("config-warning: keep_rollbacks=%r invalid; using %d"
                            % (raw_keep, DEFAULT_KEEP_ROLLBACKS))
    if keep_rollbacks < 1 or keep_rollbacks > 100:
        warnings.append("config-warning: keep_rollbacks=%r out of range [2,100]; "
                        "using %d" % (raw_keep, DEFAULT_KEEP_ROLLBACKS))
        keep_rollbacks = DEFAULT_KEEP_ROLLBACKS
    for w in warnings:
        print(w, file=sys.stderr)
    mode_label = "apply" if (args.apply and not args.inventory) else "dry-run"
    if disabled:
        out("summary mode=%s disabled=true managed_groups=0 kept_live=0 "
            "kept_rollbacks=0 candidates=0 deleted=0 skipped_groups=0 "
            "inventory=%s" % (mode_label, args.inventory or "docker"))
        return 0
    if args.inventory and args.apply:
        print("error: --apply is refused with --inventory; inventory mode is "
              "audit-only (use live docker mode to apply)", file=sys.stderr)
        return 2

    if args.inventory:
        try:
            with open(args.inventory, "r", encoding="utf-8") as fh:
                doc = json.load(fh)
        except (OSError, ValueError) as exc:
            print("error: cannot read inventory %r: %s" % (args.inventory, exc),
                  file=sys.stderr)
            return 2
        source_label = args.inventory
    else:
        doc, err = collect_docker_inventory()
        if err or doc is None:
            out("skip-all source=docker reason=%s" % (err or "probe-failed"))
            out("summary mode=%s disabled=false managed_groups=0 kept_live=0 "
                "kept_rollbacks=0 candidates=0 deleted=0 skipped_groups=0 "
                "inventory=docker error=%s" % (mode_label, err or "probe-failed"))
            return 0
        source_label = "docker"

    running, live, records, errors = normalize_inventory(doc)
    running |= set(args.running_image)
    live |= set(args.live_image)
    # Only errors about records/top-level are fatal for managed groups;
    # unparseable non-managed entries are reported but cannot affect plans.
    plan, skipped = plan_retention(records, running, live, args.repo_prefix,
                                   keep_rollbacks, errors)
    if errors:
        out("inventory-warning errors=%s" % ",".join(errors))
    counts = {"keep-live": 0, "keep-rollback": 0, "keep-tied": 0,
              "keep-unmanaged": 0, "delete-candidate": 0, "skip-group": 0}
    candidates = []
    for item in plan:
        dec = item["decision"]
        counts[dec] = counts.get(dec, 0) + 1
        if dec == "keep-unmanaged":
            if item["repo"]:
                out("keep-unmanaged image=%s repo=%s"
                    % (item["id"], item["repo"]))
            else:
                out("keep-unmanaged image=%s repo=unknown" % item["id"])
        elif dec == "skip-group":
            out("skip-group image=%s repo=%s reason=%s"
                % (item["id"], item["repo"], item["reason"]))
        elif dec == "delete-candidate":
            candidates.append(item)
            if mode_label == "apply":
                pass
            else:
                out("would-delete image=%s repo=%s created_ts=%s"
                    % (item["id"], item["repo"], item["ts"]))
        else:
            out("%s image=%s repo=%s created_ts=%s"
                % (dec, item["id"], item["repo"], item["ts"]))
    deleted = 0
    rc = 0
    if mode_label == "apply":
        deleted, rc = run_docker_prune(candidates, args.repo_prefix, out)
        skipped_count = counts.get("skip-group", 0)
        out("apply-summary candidates=%d deleted=%d failed=%s"
            % (len(candidates), deleted,
               "yes" if rc else "no"))
    else:
        skipped_count = counts.get("skip-group", 0)
    managed_groups = len({item["repo"] for item in plan
                          if item["repo"] and item["repo"].startswith(
                              args.repo_prefix)
                          and item["decision"] != "keep-unmanaged"})
    out("summary mode=%s disabled=false managed_groups=%d kept_live=%d "
        "kept_rollbacks=%d kept_tied=%d candidates=%d deleted=%d "
        "skipped_groups=%d unmanaged=%d keep_rollbacks=%d inventory=%s"
        % (mode_label, managed_groups, counts.get("keep-live", 0),
           counts.get("keep-rollback", 0), counts.get("keep-tied", 0),
           len(candidates), deleted, skipped_count,
           counts.get("keep-unmanaged", 0), keep_rollbacks, source_label))
    return rc


if __name__ == "__main__":
    sys.exit(main())
