// Package actionpath 在对外的 ":action" 路径与内部路由路径之间转换。
//
// 需求文档 §15.1 规定生命周期操作使用 `POST /instances/{id}:start` 风格，
// 但 Gin 的路由器不支持段内冒号。对外契约（openapi.yaml、SDK）保留冒号风格，
// 服务端在生成代码与处理请求时统一改写为 `/instances/{id}/_actions/start`。
// 生成代码与运行时共用本包，保证两边一致。
package actionpath

import (
	"regexp"
	"strings"
)

// Segment 是内部路径中操作段的前缀。
const Segment = "_actions"

// action 只允许小写字母、数字与连字符，避免误改写普通路径中的冒号。
var action = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// ToInternal 把最后一段形如 "<资源>:<操作>" 的路径改写为 "<资源>/_actions/<操作>"。
// 不符合规则的路径原样返回。
func ToInternal(path string) string {
	slash := strings.LastIndexByte(path, '/')
	last := path[slash+1:]
	colon := strings.LastIndexByte(last, ':')
	if colon <= 0 || !action.MatchString(last[colon+1:]) {
		return path
	}
	return path[:slash+1] + last[:colon] + "/" + Segment + "/" + last[colon+1:]
}

// ToExternal 把内部路由路径 "<资源>/_actions/<操作>" 还原为对外 "<资源>:<操作>" 路径。
// 不符合规则的路径原样返回。
func ToExternal(path string) string {
	marker := "/" + Segment + "/"
	i := strings.LastIndex(path, marker)
	if i <= 0 {
		return path
	}
	act := path[i+len(marker):]
	if !action.MatchString(act) {
		return path
	}
	return path[:i] + ":" + act
}
