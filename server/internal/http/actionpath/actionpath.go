package actionpath

import (
	"regexp"
	"strings"
)

const Segment = "_actions"

var action = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

func ToInternal(path string) string {
	slash := strings.LastIndexByte(path, '/')
	last := path[slash+1:]
	colon := strings.LastIndexByte(last, ':')
	if colon <= 0 || !action.MatchString(last[colon+1:]) {
		return path
	}
	return path[:slash+1] + last[:colon] + "/" + Segment + "/" + last[colon+1:]
}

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
