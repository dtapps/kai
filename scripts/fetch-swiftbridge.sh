#!/bin/bash
# 下载最新的 Swift 桥接库（libkai_bridge.a / libkai_bridge.dylib）。
#
# 用途：Wake 打包前把 pkg/swiftbridge/libkai_bridge_<goarch>.dylib 准备好
# （embed_arm64.go / embed_amd64.go 用 go:embed 读取，缺文件会直接编译失败）。
# 版本选择：从 GitHub Release 里挑 swiftbridge- 前缀的 tag，优先正式版（去掉
# swiftbridge-v 前缀后不含 '-'），没有正式版就取列表第一个（API 按创建时间倒序，即最新）。
# 产物落盘：解压后按架构重命名成 libkai_bridge_<arch>.dylib / .a（.a 备用，不参与 go:embed）。
#
# 用法（在仓库根目录执行）：
#   bash scripts/fetch-swiftbridge.sh                                # 只走 GitHub 官方源
#   SWIFTBRIDGE_MIRROR=daocloud bash scripts/fetch-swiftbridge.sh    # 先走 DaoCloud 镜像加速，失败回退官方源
# 可用环境变量：
#   SWIFTBRIDGE_REPO    仓库，默认 dtapps/kai
#   SWIFTBRIDGE_MIRROR  github（默认）/ daocloud
#   SWIFTBRIDGE_DEST    落盘目录，默认 pkg/swiftbridge
#   GITHUB_TOKEN        可选，读 API 用；匿名请求在共享出口 IP 上容易被限流成 403
set -euo pipefail

REPO="${SWIFTBRIDGE_REPO:-dtapps/kai}"
MIRROR="${SWIFTBRIDGE_MIRROR:-github}"
DEST="${SWIFTBRIDGE_DEST:-pkg/swiftbridge}"
UA="kai-fetch-swiftbridge/1.0"

# 源顺序：DaoCloud 镜像只是把域名前缀换掉，路径与官方完全一致。
# API 走镜像同样有效（files.m.daocloud.io/api.github.com/...），可绕开 CNB 出口 IP 被 GitHub 限流。
if [ "${MIRROR}" = "daocloud" ]; then
  API_BASES=("https://files.m.daocloud.io/api.github.com" "https://api.github.com")
  DL_BASES=("https://files.m.daocloud.io/github.com" "https://github.com")
else
  API_BASES=("https://api.github.com")
  DL_BASES=("https://github.com")
fi

CURL_HEADERS=(-A "${UA}" -H 'Accept: application/vnd.github+json')
if [ -n "${GITHUB_TOKEN:-}" ]; then
  CURL_HEADERS+=(-H "Authorization: Bearer ${GITHUB_TOKEN}")
fi

# 逐个源拉 Release 列表，拿到 JSON 就停
JSON=""
for base in "${API_BASES[@]}"; do
  echo "读取 Release 列表：${base}/repos/${REPO}/releases"
  if JSON="$(curl -fsSL -m 60 "${CURL_HEADERS[@]}" "${base}/repos/${REPO}/releases?per_page=100")"; then
    break
  fi
  JSON=""
  echo "::warning::读取失败，切换下一个源：${base}"
done
if [ -z "${JSON}" ]; then
  echo "::error::读取 ${REPO} 的 Release 列表失败"
  exit 1
fi

# 用 node 解析（镜像里没有 jq，node 一定有）：筛出 swiftbridge- 前缀的 Release，
# 优先正式版（去掉 swiftbridge-v 前缀后不含 '-'），否则退回列表第一个（最新）。
# 依次输出：选中的 tag、arm64 下载地址、amd64 下载地址。
SELECTED="$(printf '%s' "${JSON}" | node -e '
  const fs = require("fs");
  const rel = JSON.parse(fs.readFileSync(0, "utf8")).filter((r) => r.tag_name.startsWith("swiftbridge-"));
  if (rel.length === 0) { console.error("未找到 swiftbridge- 前缀的 Release"); process.exit(1); }
  const pick = rel.find((r) => !r.tag_name.replace(/^swiftbridge-v/, "").includes("-")) || rel[0];
  const url = (suffix) => {
    const asset = (pick.assets || []).find((a) => a.browser_download_url.endsWith(suffix));
    return asset ? asset.browser_download_url : "";
  };
  console.log(pick.tag_name);
  console.log(url("-darwin-arm64.tar.gz"));
  console.log(url("-darwin-amd64.tar.gz"));
')"

TAG="$(printf '%s\n' "${SELECTED}" | sed -n '1p')"
ARM64_URL="$(printf '%s\n' "${SELECTED}" | sed -n '2p')"
AMD64_URL="$(printf '%s\n' "${SELECTED}" | sed -n '3p')"
echo "选中的桥接库版本：${TAG}"

TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT

# $1=架构 $2=GitHub 官方下载地址；按 DL_BASES 顺序逐个源重试，落到 ${TMP}/bridge-<arch>.tar.gz
fetch() {
  local arch="$1" url="$2" path base
  path="${url#https://github.com/}"
  for base in "${DL_BASES[@]}"; do
    if curl -fsSL --retry 3 --retry-delay 2 -o "${TMP}/bridge-${arch}.tar.gz" "${base}/${path}"; then
      echo "下载 ${arch}：${base}/${path}"
      return 0
    fi
    echo "::warning::下载失败，切换下一个源：${base}/${path}"
  done
  echo "::error::下载 ${arch} 桥接库失败"
  return 1
}

mkdir -p "${DEST}"
for arch in arm64 amd64; do
  case "${arch}" in
    arm64) URL="${ARM64_URL}" ;;
    amd64) URL="${AMD64_URL}" ;;
  esac
  if [ -z "${URL}" ]; then
    echo "::error::${TAG} 缺少 darwin-${arch} 的 tar.gz 产物"
    exit 1
  fi

  fetch "${arch}" "${URL}"

  mkdir -p "${TMP}/x-${arch}"
  tar -xzf "${TMP}/bridge-${arch}.tar.gz" -C "${TMP}/x-${arch}"
  # 压缩包内是 swiftbridge-<version>-darwin-<arch>/ 目录，原始文件名不变，落盘时按架构重命名
  src="$(find "${TMP}/x-${arch}" -maxdepth 2 -type d -name "*-darwin-${arch}" | head -n 1)"
  cp -f "${src}/libkai_bridge.dylib" "${DEST}/libkai_bridge_${arch}.dylib"
  cp -f "${src}/libkai_bridge.a" "${DEST}/libkai_bridge_${arch}.a"
done

echo "桥接库产物："
ls -l "${DEST}"/libkai_bridge_*
