package buildinfo

// Version 发布版本号（tag 去掉 v 前缀，不含 v）。
// 该声明是静态字符串字面量：wails.yaml 通过 project.version_file + project.version_symbol
// 读取本文件作为打包版本，构建前由 make wake-build 用 wails3-wake-cli govar 写入。
// Wake 要求这里必须是合法 semver（major.minor.patch），本地默认值 0.0.0 同时是开发态标志：
// IsDev() 判断 Version == "0.0.0"，发布构建写入真实版本后即为正式态。
var Version = "0.0.0"
