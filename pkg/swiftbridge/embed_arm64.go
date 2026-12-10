//go:build darwin && arm64

package swiftbridge

import _ "embed"

// dylibEmbed 内嵌 arm64 架构的 Swift 桥接库。
// 发布产物由 CI 从 swiftbridge Release 下载后落到本目录（libkai_bridge_arm64.dylib），
// 本地由 scripts/build.sh 按 GOARCH 产出；架构不匹配的 dylib 在 dlopen 阶段会直接失败，
// 故按构建目标架构（darwin/arm64）用 build tag 分开内嵌。
//
//go:embed libkai_bridge_arm64.dylib
var dylibEmbed []byte
