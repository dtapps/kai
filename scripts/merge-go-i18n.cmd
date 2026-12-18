@echo off
REM 合并 Go 后端 i18n 拆分文件到主文件（Windows 版本）
REM 用法: scripts\merge-go-i18n.cmd

chcp 65001 >nul
setlocal enabledelayedexpansion

set "SPLIT_DIR=%~dp0..\internal\i18n\locales\split"
set "LOCALES_DIR=%~dp0..\internal\i18n\locales"
for %%I in ("%~dp0..") do set "ROOT_DIR=%%~fI"
for %%I in ("%SPLIT_DIR%") do set "ABS_SPLIT_DIR=%%~fI"
set "REL_SPLIT_DIR=!ABS_SPLIT_DIR:%ROOT_DIR%\=!"
set "REL_SPLIT_DIR=!REL_SPLIT_DIR:\=/!"

echo === Go 后端 i18n 文件合并 ===

for %%L in (zh-CN en-US) do (
    call :merge_locale %%L
    if errorlevel 1 exit /b 1
)

echo 完成!
exit /b 0

:merge_locale
set "locale=%~1"
set "LOCALE_SPLIT_DIR=%SPLIT_DIR%\%locale%"
if not exist "!LOCALE_SPLIT_DIR!" goto :missing_dir

echo 合并 !locale! ...

REM Windows 下 jq 不展开 glob，用 for 收集所有 json 文件路径
set "FILES="
for %%F in ("!LOCALE_SPLIT_DIR!\*.json") do set "FILES=!FILES! %%F"
if not defined FILES goto :no_files

set "tmp_merged=%TEMP%\i18n-!locale!-!RANDOM!-merged.json"
set "tmp_output=%TEMP%\i18n-!locale!-!RANDOM!-output.json"
set "output_file=!LOCALES_DIR!\!locale!.json"

REM 用 jq 合并 split 目录下的所有 json
jq -s "reduce .[] as $f ({}; . * $f)" !FILES! > "!tmp_merged!"
if errorlevel 1 goto :fail_jq_merge

REM 添加注释头并按键排序
set "comment=⚠️ 此文件由 make i18n 自动生成，请勿手动编辑！修改请编辑 !REL_SPLIT_DIR! 目录下的文件后重新合并。"
jq --arg k "_comment" --arg c "!comment!" "to_entries | ([{key: $k, value: $c}] + .) | sort_by(.key) | from_entries" "!tmp_merged!" > "!tmp_output!"
if errorlevel 1 goto :fail_jq_output

move /y "!tmp_output!" "!output_file!" >nul
if errorlevel 1 goto :fail_move
del "!tmp_merged!" 2>nul

for /f %%A in ('jq "length" "!output_file!"') do (
    echo   -^> internal\i18n\locales\!locale!.json %%A keys
)
exit /b 0

:fail_jq_merge
echo 错误: jq 合并 !locale! 失败 1>&2
del "!tmp_merged!" 2>nul
exit /b 1

:fail_jq_output
echo 错误: jq 生成 !locale! 失败 1>&2
del "!tmp_merged!" "!tmp_output!" 2>nul
exit /b 1

:fail_move
echo 错误: 无法写入 !output_file! 1>&2
del "!tmp_merged!" "!tmp_output!" 2>nul
exit /b 1

:no_files
echo 错误: !REL_SPLIT_DIR!/!locale! 下没有 json 文件 1>&2
exit /b 1

:missing_dir
echo 跳过 !locale! (目录不存在: !REL_SPLIT_DIR!/!locale!)
exit /b 0
