#!/bin/bash
# 合并 Go 后端 i18n 拆分文件到主文件
# 用法: ./scripts/merge-go-i18n.sh
#
# 目录结构:
#   internal/i18n/locales/split/
#   ├── zh-CN/
#   │   ├── errors.json
#   │   ├── logs.json
#   │   ├── messages.json
#   │   ├── notifications.json
#   │   └── other.json
#   └── en-US/
#       └── (同上)
#
# 输出:
#   internal/i18n/locales/zh-CN.json
#   internal/i18n/locales/en-US.json

set -e

for cmd in jq mktemp; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "错误: 缺少依赖命令 $cmd" >&2
    exit 1
  fi
done

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_DIR="$(dirname "$SCRIPT_DIR")"
SPLIT_DIR="$PROJECT_DIR/internal/i18n/locales/split"
LOCALES_DIR="$PROJECT_DIR/internal/i18n/locales"

merge_locale() {
  local locale="$1"
  local split_dir="$SPLIT_DIR/$locale"
  local output_file="$LOCALES_DIR/$locale.json"
  local files sorted_files file tmp_file count

  files=()
  sorted_files=()

  if [ ! -d "$split_dir" ]; then
    echo "跳过 $locale (目录不存在: ${split_dir#$PROJECT_DIR/})"
    return 0
  fi

  echo "合并 $locale ..."

  shopt -s nullglob
  files=("$split_dir"/*.json)
  shopt -u nullglob
  if [ "${#files[@]}" -eq 0 ]; then
    echo "错误: ${split_dir#$PROJECT_DIR/} 下没有 json 文件" >&2
    return 1
  fi

  while IFS= read -r file; do
    sorted_files+=("$file")
  done <<< "$(printf '%s\n' "${files[@]}" | LC_ALL=C sort)"

  tmp_file=$(mktemp)

  # 一次性读取所有 split 文件并用 reduce 深度合并，避免逐文件 `.[0] * .[1]`
  # 累加在某些 jq 版本下丢键（如 app.name_version）的问题。
  if ! jq -s 'reduce .[] as $f ({}; . * $f)' "${sorted_files[@]}" >"$tmp_file"; then
    echo "错误: jq 合并 $locale 失败" >&2
    rm -f "$tmp_file"
    return 1
  fi

  # 注意：不能用 `.[1:]` 切片来跳过 _comment 再排序——jq 对拼接数组做切片会丢失
  # 元素（曾导致 app.name_version 等首键从合并产物中消失）。正确做法是把 _comment
  # 一并并入数组后整体 sort_by(.key)，再 from_entries。
  local comment="⚠️ 此文件由 make i18n 自动生成，请勿手动编辑！修改请编辑 ${SPLIT_DIR#$PROJECT_DIR/} 目录下的文件后重新合并。"
  if ! jq --arg k "_comment" --arg c "$comment" 'to_entries | ([{key: $k, value: $c}] + .) | sort_by(.key) | from_entries' "$tmp_file" >"$output_file"; then
    echo "错误: jq 生成 $locale 失败" >&2
    rm -f "$tmp_file"
    return 1
  fi
  rm -f "$tmp_file"

  if ! count=$(jq 'length' "$output_file"); then
    echo "错误: jq 统计 $locale 键数失败" >&2
    return 1
  fi
  echo "  -> ${output_file#$PROJECT_DIR/} ($count keys)"
}

# 主流程
echo "=== Go 后端 i18n 文件合并 ==="
echo ""

merge_locale "zh-CN"
merge_locale "en-US"

echo ""
echo "完成!"
