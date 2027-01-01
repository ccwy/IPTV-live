package frontend

import "embed"

// StaticFS 前端静态资源（player.html + css/js/img），编译进单一二进制。
//
//go:embed player.html access.html css js img
var StaticFS embed.FS
