#!/usr/bin/env bash
# 同步 Windows 发布资产到公开仓 stickland1101/bridge-release 的 GitHub Release。
#
# 资产集与公开仓 v0.1.0 一致（bridge-windows-amd64.exe + 同名 .sha256 +
# install-bridge.ps1），并附带 scripts/build-windows.sh 产出的
# uninstall-bridge.ps1 / SHA256SUMS（存在才同步，不存在不报错）。
# 不做 arm64：已验证镜像只提供 amd64（dash 安装命令显式固定 amd64），
# 同步 arm64 资产会与 v0.1.0 口径不一致。
#
# 环境变量（只引用名字，值由 CI secret 注入，本脚本从不打印）：
#   TAG                 必填：vX.Y.Z 或 windows-vX.Y.Z（归一化为 vX.Y.Z）
#   DIST_DIR            默认 dist/windows（scripts/build-windows.sh 的 OUT）
#   TARGET_REPO         默认 stickland1101/bridge-release
#   DRY_RUN             =1 时只做本地校验并打印计划动作，不发任何请求、
#                       不需要 token、不创建/修改/删除任何 release 资产
#   BRIDGE_RELEASE_PAT  必填（非 dry-run）：对 bridge-release 有 Contents 写权限的 PAT
#                       缺失即 fail-loud 退出；不再静默回退 GHCR_PAT（GHCR_PAT 只
#                       用于 GHCR 镜像推送，不用于跨仓 release 同步）
#   GITHUB_API_BASE     默认 https://api.github.com（仅本地 mock 回测覆盖）
#
# 行为（非 dry-run，幂等替换）：按 TAG 找 release，不存在则创建（非 draft）；
# 同名旧资产先删除再上传，避免 GitHub 同名资产冲突。校验失败在任何
# 网络写操作之前本地退出。
set -euo pipefail

TAG_INPUT="${TAG:-}"
DIST_DIR="${DIST_DIR:-dist/windows}"
TARGET_REPO="${TARGET_REPO:-stickland1101/bridge-release}"
DRY_RUN="${DRY_RUN:-0}"
API_BASE="${GITHUB_API_BASE:-https://api.github.com}"
API_BASE="${API_BASE%/}"

die() { echo "sync-bridge-release: ERROR: $*" >&2; exit 1; }
info() { echo "sync-bridge-release: $*"; }

[ -n "$TAG_INPUT" ] || die "TAG is required (e.g. TAG=v0.1.0)"
VERSION="${TAG_INPUT#windows-v}"
VERSION="${VERSION#v}"
case "$VERSION" in
  *[!0-9A-Za-z.-]*|"") die "TAG=$TAG_INPUT does not normalize to a version" ;;
esac
TAG="v${VERSION}"
case "$VERSION" in
  [0-9]*) ;;
  *) die "TAG=$TAG_INPUT does not normalize to a numeric version" ;;
esac
PRERELEASE=false
case "$VERSION" in *-*) PRERELEASE=true ;; esac

REQUIRED_ASSETS="bridge-windows-amd64.exe bridge-windows-amd64.exe.sha256 install-bridge.ps1"
OPTIONAL_ASSETS="uninstall-bridge.ps1 SHA256SUMS"

[ -d "$DIST_DIR" ] || die "DIST_DIR=$DIST_DIR not found (run scripts/build-windows.sh first)"
ASSETS=""
for a in $REQUIRED_ASSETS; do
  [ -f "$DIST_DIR/$a" ] || die "required asset missing: $DIST_DIR/$a"
  ASSETS="$ASSETS $a"
done
for a in $OPTIONAL_ASSETS; do
  if [ -f "$DIST_DIR/$a" ]; then ASSETS="$ASSETS $a"; else info "optional asset absent, skip: $a"; fi
done
if [ -f "$DIST_DIR/VERSION" ]; then
  BUILT_VERSION="$(tr -d '[:space:]' < "$DIST_DIR/VERSION")"
  [ "$BUILT_VERSION" = "$VERSION" ] || die "VERSION file ($BUILT_VERSION) != TAG version ($VERSION); rebuild with matching VERSION"
fi

# 本地校验（任何模式都先在本地做，失败绝不发布）。
(cd "$DIST_DIR" && sha256sum -c bridge-windows-amd64.exe.sha256 >/dev/null) \
  || die "bridge-windows-amd64.exe.sha256 does not match exe"
if [ -f "$DIST_DIR/SHA256SUMS" ]; then
  (cd "$DIST_DIR" && sha256sum -c SHA256SUMS >/dev/null) || die "SHA256SUMS verification failed"
fi
info "local checks OK: tag=$TAG repo=$TARGET_REPO assets=$(echo "$ASSETS" | sed 's/^ //')"

if [ "$DRY_RUN" = "1" ]; then
  echo "[dry-run] GET  $API_BASE/repos/$TARGET_REPO/releases/tags/$TAG (404 -> create)" >&2
  echo "[dry-run] POST $API_BASE/repos/$TARGET_REPO/releases {tag_name:$TAG, name:\"bridge executor $TAG\", draft:false, prerelease:$PRERELEASE} (only if missing)" >&2
  for a in $ASSETS; do
    echo "[dry-run] DELETE same-name asset (if any) then POST upload $DIST_DIR/$a -> release $TAG as $a" >&2
  done
  echo "[dry-run] done: no requests sent, no token required/read" >&2
  exit 0
fi

TOKEN="${BRIDGE_RELEASE_PAT:-}"
[ -n "$TOKEN" ] || die "BRIDGE_RELEASE_PAT is not set: cross-repo release sync needs a PAT with Contents write access to stickland1101/bridge-release (configure the secret / add it to the cnb-keys envs.yaml allowlist; name only, value injected by CI; no silent GHCR_PAT fallback)"
command -v python3 >/dev/null 2>&1 || die "python3 required for JSON parsing in non-dry-run mode"
command -v curl >/dev/null 2>&1 || die "curl required"

TMP_BODY="$(mktemp)"
trap 'rm -f "$TMP_BODY"' EXIT
api() { # api METHOD URL [curl args...]; body in $TMP_BODY, prints http code
  local method="$1" url="$2"; shift 2
  curl -sS -X "$method" -o "$TMP_BODY" -w '%{http_code}' \
    -H "Authorization: Bearer $TOKEN" \
    -H "Accept: application/vnd.github+json" \
    -H "X-GitHub-Api-Version: 2022-11-28" \
    "$@" "$url"
}
json_field() { python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get(sys.argv[2],""))' "$TMP_BODY" "$1"; }

CODE="$(api GET "$API_BASE/repos/$TARGET_REPO/releases/tags/$TAG")"
if [ "$CODE" = "404" ]; then
  info "release $TAG not found, creating"
  CREATE_BODY="$(mktemp)"
  python3 -c 'import json,sys; json.dump({"tag_name":sys.argv[1],"name":"bridge executor "+sys.argv[1],"draft":False,"prerelease":sys.argv[2]=="true"}, open(sys.argv[3],"w"))' "$TAG" "$PRERELEASE" "$CREATE_BODY"
  CODE="$(api POST "$API_BASE/repos/$TARGET_REPO/releases" -H "Content-Type: application/json" --data @"$CREATE_BODY")"
  rm -f "$CREATE_BODY"
  [ "$CODE" = "201" ] || die "create release failed http=$CODE body=$(cat "$TMP_BODY") (check BRIDGE_RELEASE_PAT can write $TARGET_REPO)"
elif [ "$CODE" != "200" ]; then
  die "get release http=$CODE body=$(cat "$TMP_BODY") (check BRIDGE_RELEASE_PAT can read/write $TARGET_REPO)"
else
  info "release $TAG exists"
fi
RELEASE_ID="$(json_field id)"
UPLOAD_URL_RAW="$(json_field upload_url)"
UPLOAD_URL="${UPLOAD_URL_RAW%%\{*}"
[ -n "$RELEASE_ID" ] && [ -n "$UPLOAD_URL" ] || die "release response missing id/upload_url"

# 删除同名旧资产（幂等替换）。列表先快照到独立文件：api() 的后续响应
# 会覆写 $TMP_BODY，若直接逐个从中解析，首个 DELETE 的空 204 响应会毁掉列表。
CODE="$(api GET "$API_BASE/repos/$TARGET_REPO/releases/$RELEASE_ID/assets")"
[ "$CODE" = "200" ] || die "list assets http=$CODE"
TMP_ASSETS="$(mktemp)"; trap 'rm -f "$TMP_BODY" "$TMP_ASSETS"' EXIT; cp "$TMP_BODY" "$TMP_ASSETS"
for a in $ASSETS; do
  OLD_ID="$(python3 -c 'import json,sys
for x in json.load(open(sys.argv[1])):
    if x.get("name")==sys.argv[2]: print(x.get("id","")); break' "$TMP_ASSETS" "$a")"
  if [ -n "$OLD_ID" ]; then
    CODE="$(api DELETE "$API_BASE/repos/$TARGET_REPO/releases/assets/$OLD_ID")"
    case "$CODE" in 204|200) info "deleted old asset $a (id=$OLD_ID)" ;; *) die "delete asset $a http=$CODE" ;; esac
  fi
done

for a in $ASSETS; do
  case "$a" in
    *.ps1) CT="text/plain; charset=utf-8" ;;
    *.sha256|SHA256SUMS) CT="text/plain; charset=utf-8" ;;
    *) CT="application/octet-stream" ;;
  esac
  CODE="$(api POST "$UPLOAD_URL?name=$a" -H "Content-Type: $CT" --data-binary @"$DIST_DIR/$a")"
  case "$CODE" in 201|200) info "uploaded $a" ;; *) die "upload $a http=$CODE body=$(cat "$TMP_BODY")" ;; esac
done
info "synced $TAG -> $TARGET_REPO ($(echo "$ASSETS" | sed 's/^ //'))"
