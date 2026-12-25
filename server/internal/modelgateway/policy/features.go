package policy

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const maxFeatureWalkDepth = 16

var nullLiteral = []byte("null")

type Features struct {
	HasTools     bool
	HasImages    bool
	MessageChars int
}

type lastUserRef struct {
	span       wire.Span
	isReminder bool
}

type lastUserTracker struct {
	enabled    bool
	proto      wire.Protocol
	singleSpan wire.Span
	replied    bool
	curRun     []lastUserRef
	curRunBuf  [4]lastUserRef
	bestRun    []lastUserRef
	bestRunBuf [4]lastUserRef
}

func (t *lastUserTracker) init(proto wire.Protocol) {
	t.enabled = true
	t.proto = proto
	t.curRun = t.curRunBuf[:0]
	t.bestRun = t.bestRunBuf[:0]
}

func (t *lastUserTracker) flushResponsesRun() {
	if len(t.curRun) > 0 {
		t.bestRun = append(t.bestRun[:0], t.curRun...)
		t.curRun = t.curRun[:0]
	}
}

func ExtractFeatures(proto wire.Protocol, body []byte) (Features, bool) {
	f, _, ok := extractFeaturesInternal(proto, body, false)
	return f, ok
}

func ExtractFeaturesWithLastUser(proto wire.Protocol, body []byte) (Features, string, bool) {
	return extractFeaturesInternal(proto, body, true)
}

func ExtractFeaturesFromFields(proto wire.Protocol, src []byte, fields []wire.TopLevelField) (Features, bool) {
	f, _, ok := extractFeaturesFromFieldsInternal(proto, src, fields, false)
	return f, ok
}

func ExtractFeaturesFromFieldsWithLastUser(proto wire.Protocol, src []byte, fields []wire.TopLevelField) (Features, string, bool) {
	return extractFeaturesFromFieldsInternal(proto, src, fields, true)
}

func extractFeaturesInternal(proto wire.Protocol, body []byte, wantLastUser bool) (Features, string, bool) {
	n := len(body)
	pos := wire.SkipJSONSpace(body, 0)
	if pos >= n || body[pos] != '{' {
		return Features{}, "", false
	}
	pos = wire.SkipJSONSpace(body, pos+1)
	if pos >= n {
		return Features{}, "", false
	}
	if body[pos] == '}' {
		pos = wire.SkipJSONSpace(body, pos+1)
		return Features{}, "", pos == n
	}

	var f Features
	var tr *lastUserTracker
	if wantLastUser {
		tr = new(lastUserTracker)
		tr.init(proto)
	}

	for {
		keyStart := pos
		keyEnd, hasEsc, hasNonASCII, valid := wire.ScanJSONStringMeta(body, pos)
		if !valid {
			return Features{}, "", false
		}
		pos = wire.SkipJSONSpace(body, keyEnd)
		if pos >= n || body[pos] != ':' {
			return Features{}, "", false
		}
		valStart := wire.SkipJSONSpace(body, pos+1)
		if valStart >= n {
			return Features{}, "", false
		}
		kf := wire.TopLevelField{
			KeyStart:    keyStart,
			KeyEnd:      keyEnd,
			HasEscape:   hasEsc,
			HasNonASCII: hasNonASCII,
		}

		var valEnd int
		var ok bool
		switch {
		case kf.KeyEqualFold(body, "tools"):
			if body[valStart] == '[' && wire.HasNonEmptyArray(body[valStart:]) {
				f.HasTools = true
			}
			valEnd, ok = wire.SkipJSONValue(body, valStart)
		case proto == wire.Chat && kf.KeyEqualFold(body, "functions"):
			if body[valStart] == '[' && wire.HasNonEmptyArray(body[valStart:]) {
				f.HasTools = true
			}
			valEnd, ok = wire.SkipJSONValue(body, valStart)
		case proto == wire.Anthropic && kf.KeyEqualFold(body, "system"):
			valEnd, ok = walkContentAt(body, valStart, &f, 0)
		case (proto == wire.Anthropic || proto == wire.Chat) && kf.KeyEqualFold(body, "messages"):
			valEnd, ok = walkMessagesAt(proto, body, valStart, &f, tr, 0)
		case proto == wire.Responses && kf.KeyEqualFold(body, "instructions"):
			valEnd, ok = walkContentAt(body, valStart, &f, 0)
		case proto == wire.Responses && kf.KeyEqualFold(body, "input"):
			valEnd, ok = walkResponsesInputAt(body, valStart, &f, tr, 0)
		case proto == wire.Gemini && (kf.KeyEqualFold(body, "systeminstruction") || kf.KeyEqualFold(body, "system_instruction")):
			valEnd, ok = walkGeminiContentAt(body, valStart, &f, nil, 0)
		case proto == wire.Gemini && kf.KeyEqualFold(body, "contents"):
			valEnd, ok = walkGeminiContentsAt(body, valStart, &f, tr, 0)
		default:
			valEnd, ok = wire.SkipJSONValue(body, valStart)
		}
		if !ok {
			return Features{}, "", false
		}

		pos = wire.SkipJSONSpace(body, valEnd)
		if pos >= n {
			return Features{}, "", false
		}
		if body[pos] == ',' {
			pos = wire.SkipJSONSpace(body, pos+1)
			continue
		}
		if body[pos] == '}' {
			pos = wire.SkipJSONSpace(body, pos+1)
			if pos != n {
				return Features{}, "", false
			}
			var lastUser string
			if tr != nil {
				lastUser = decodeLastUserText(proto, body, tr)
			}
			return f, lastUser, true
		}
		return Features{}, "", false
	}
}

func extractFeaturesFromFieldsInternal(proto wire.Protocol, src []byte, fields []wire.TopLevelField, wantLastUser bool) (Features, string, bool) {
	var f Features
	var tr *lastUserTracker
	if wantLastUser {
		tr = new(lastUserTracker)
		tr.init(proto)
	}
	for i := range fields {
		kf := &fields[i]
		valStart := kf.ValStart
		switch {
		case kf.KeyEqualFold(src, "tools"):
			if valStart < kf.ValEnd && src[valStart] == '[' && wire.HasNonEmptyArray(src[valStart:kf.ValEnd]) {
				f.HasTools = true
			}
		case proto == wire.Chat && kf.KeyEqualFold(src, "functions"):
			if valStart < kf.ValEnd && src[valStart] == '[' && wire.HasNonEmptyArray(src[valStart:kf.ValEnd]) {
				f.HasTools = true
			}
		case proto == wire.Anthropic && kf.KeyEqualFold(src, "system"):
			if _, ok := walkContentAt(src, valStart, &f, 0); !ok {
				return Features{}, "", false
			}
		case (proto == wire.Anthropic || proto == wire.Chat) && kf.KeyEqualFold(src, "messages"):
			if _, ok := walkMessagesAt(proto, src, valStart, &f, tr, 0); !ok {
				return Features{}, "", false
			}
		case proto == wire.Responses && kf.KeyEqualFold(src, "instructions"):
			if _, ok := walkContentAt(src, valStart, &f, 0); !ok {
				return Features{}, "", false
			}
		case proto == wire.Responses && kf.KeyEqualFold(src, "input"):
			if _, ok := walkResponsesInputAt(src, valStart, &f, tr, 0); !ok {
				return Features{}, "", false
			}
		case proto == wire.Gemini && (kf.KeyEqualFold(src, "systeminstruction") || kf.KeyEqualFold(src, "system_instruction")):
			if _, ok := walkGeminiContentAt(src, valStart, &f, nil, 0); !ok {
				return Features{}, "", false
			}
		case proto == wire.Gemini && kf.KeyEqualFold(src, "contents"):
			if _, ok := walkGeminiContentsAt(src, valStart, &f, tr, 0); !ok {
				return Features{}, "", false
			}
		}
	}
	var lastUser string
	if tr != nil {
		lastUser = decodeLastUserText(proto, src, tr)
	}
	return f, lastUser, true
}

func walkMessagesAt(proto wire.Protocol, b []byte, pos int, f *Features, tr *lastUserTracker, depth int) (int, bool) {
	if depth >= maxFeatureWalkDepth || pos >= len(b) || b[pos] != '[' {
		return wire.SkipJSONValue(b, pos)
	}
	n := len(b)
	pos = wire.SkipJSONSpace(b, pos+1)
	if pos >= n {
		return 0, false
	}
	if b[pos] == ']' {
		return pos + 1, true
	}
	for {
		if b[pos] != '{' {
			var ok bool
			pos, ok = wire.SkipJSONValue(b, pos)
			if !ok {
				return 0, false
			}
		} else {
			var ok bool
			pos, ok = walkMessageObjAt(proto, b, pos, f, tr, depth)
			if !ok {
				return 0, false
			}
		}
		pos = wire.SkipJSONSpace(b, pos)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ',' {
			pos = wire.SkipJSONSpace(b, pos+1)
			continue
		}
		if b[pos] == ']' {
			return pos + 1, true
		}
		return 0, false
	}
}

func walkMessageObjAt(proto wire.Protocol, b []byte, pos int, f *Features, tr *lastUserTracker, depth int) (int, bool) {
	n := len(b)
	pos = wire.SkipJSONSpace(b, pos+1)
	if pos >= n {
		return 0, false
	}
	if b[pos] == '}' {
		return pos + 1, true
	}
	roleIsUser := false
	hasUserText := false
	var contentSpan wire.Span
	hasExactContent := false

	for {
		keyStart := pos
		keyEnd, hasEsc, hasNonASCII, valid := wire.ScanJSONStringMeta(b, pos)
		if !valid {
			return 0, false
		}
		pos = wire.SkipJSONSpace(b, keyEnd)
		if pos >= n || b[pos] != ':' {
			return 0, false
		}
		valStart := wire.SkipJSONSpace(b, pos+1)
		if valStart >= n {
			return 0, false
		}
		kf := wire.TopLevelField{
			KeyStart:    keyStart,
			KeyEnd:      keyEnd,
			HasEscape:   hasEsc,
			HasNonASCII: hasNonASCII,
		}
		var valEnd int
		var ok bool
		if kf.KeyEqualFold(b, "content") {
			var foundText bool
			valEnd, ok = walkContentAtTrack(proto, b, valStart, f, depth+1, tr != nil && tr.enabled, &foundText)
			if ok && tr != nil && tr.enabled {
				isExact := kf.KeyEquals(b, "content")
				if isExact || !hasExactContent {
					if isExact {
						hasExactContent = true
					}
					contentSpan = wire.Span{Start: valStart, End: valEnd}
					hasUserText = foundText
				}
			}
		} else if tr != nil && tr.enabled && kf.KeyEqualFold(b, "role") {
			valEnd, ok = wire.SkipJSONValue(b, valStart)
			if ok && wire.JSONStringEquals(b[valStart:valEnd], "user") {
				roleIsUser = true
			}
		} else {
			valEnd, ok = wire.SkipJSONValue(b, valStart)
		}
		if !ok {
			return 0, false
		}
		pos = wire.SkipJSONSpace(b, valEnd)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ',' {
			pos = wire.SkipJSONSpace(b, pos+1)
			continue
		}
		if b[pos] == '}' {
			if tr != nil && tr.enabled && roleIsUser && hasUserText && contentSpan.End > contentSpan.Start {
				tr.singleSpan = contentSpan
			}
			return pos + 1, true
		}
		return 0, false
	}
}

func walkResponsesInputAt(b []byte, pos int, f *Features, tr *lastUserTracker, depth int) (int, bool) {
	if depth >= maxFeatureWalkDepth || pos >= len(b) {
		return wire.SkipJSONValue(b, pos)
	}
	switch b[pos] {
	case '"':
		end, dlen, ok := wire.ScanJSONStringDecodedLen(b, pos)
		if !ok {
			return 0, false
		}
		f.MessageChars += dlen
		if tr != nil && tr.enabled && dlen > 0 {
			tr.curRun = append(tr.curRun[:0], lastUserRef{span: wire.Span{Start: pos, End: end}})
			tr.flushResponsesRun()
		}
		return end, true
	case '[':
		n := len(b)
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ']' {
			return pos + 1, true
		}
		for {
			var ok bool
			pos, ok = walkResponsesItemAt(b, pos, f, tr, depth+1)
			if !ok {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, pos)
			if pos >= n {
				return 0, false
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				continue
			}
			if b[pos] == ']' {
				if tr != nil && tr.enabled {
					tr.flushResponsesRun()
				}
				return pos + 1, true
			}
			return 0, false
		}
	case '{':
		end, ok := walkResponsesItemAt(b, pos, f, tr, depth+1)
		if ok && tr != nil && tr.enabled {
			tr.flushResponsesRun()
		}
		return end, ok
	default:
		return wire.SkipJSONValue(b, pos)
	}
}

func walkResponsesItemAt(b []byte, pos int, f *Features, tr *lastUserTracker, depth int) (int, bool) {
	if depth >= maxFeatureWalkDepth || pos >= len(b) || b[pos] != '{' {
		return walkContentAt(b, pos, f, depth)
	}
	n := len(b)
	pos = wire.SkipJSONSpace(b, pos+1)
	if pos >= n {
		return 0, false
	}
	if b[pos] == '}' {
		return pos + 1, true
	}

	isToolSearch := false
	hasNonEmptyTools := false

	var (
		typeSpan      wire.Span
		roleSpan      wire.Span
		contentSpan   wire.Span
		contentHasTxt bool
	)

	for {
		keyStart := pos
		keyEnd, hasEsc, hasNonASCII, valid := wire.ScanJSONStringMeta(b, pos)
		if !valid {
			return 0, false
		}
		pos = wire.SkipJSONSpace(b, keyEnd)
		if pos >= n || b[pos] != ':' {
			return 0, false
		}
		valStart := wire.SkipJSONSpace(b, pos+1)
		if valStart >= n {
			return 0, false
		}
		kf := wire.TopLevelField{
			KeyStart:    keyStart,
			KeyEnd:      keyEnd,
			HasEscape:   hasEsc,
			HasNonASCII: hasNonASCII,
		}
		var valEnd int
		var ok bool
		switch {
		case kf.KeyEqualFold(b, "type"):
			valEnd, ok = wire.SkipJSONValue(b, valStart)
			if ok && b[valStart] == '"' {
				rawType := b[valStart:valEnd]
				typeSpan = wire.Span{Start: valStart, End: valEnd}
				if wire.JSONStringEqualFold(rawType, "tool_search_output") {
					isToolSearch = true
				} else if isImageContentType(rawType) {
					f.HasImages = true
				}
			}
		case kf.KeyEqualFold(b, "tools"):
			if b[valStart] == '[' && wire.HasNonEmptyArray(b[valStart:]) {
				hasNonEmptyTools = true
			}
			valEnd, ok = wire.SkipJSONValue(b, valStart)
		case kf.KeyEqualFold(b, "role"):
			valEnd, ok = wire.SkipJSONValue(b, valStart)
			if ok && b[valStart] == '"' {
				roleSpan = wire.Span{Start: valStart, End: valEnd}
			}
		case kf.KeyEqualFold(b, "image_url"):
			valEnd, ok = wire.SkipJSONValue(b, valStart)
			if ok && !bytes.Equal(b[valStart:valEnd], nullLiteral) {
				f.HasImages = true
			}
		case kf.KeyEqualFold(b, "text"):
			if b[valStart] == '"' {
				var dlen int
				valEnd, dlen, ok = wire.ScanJSONStringDecodedLen(b, valStart)
				if ok {
					f.MessageChars += dlen
				}
			} else {
				valEnd, ok = wire.SkipJSONValue(b, valStart)
			}
		case kf.KeyEqualFold(b, "source"):
			valEnd, ok = walkSourceAt(b, valStart, f, depth+1)
		case kf.KeyEqualFold(b, "content"):
			var foundTxt bool
			valEnd, ok = walkContentAtTrack(wire.Responses, b, valStart, f, depth+1, tr != nil && tr.enabled, &foundTxt)
			if ok && tr != nil && tr.enabled {
				contentSpan = wire.Span{Start: valStart, End: valEnd}
				contentHasTxt = foundTxt
			}
		case kf.KeyEqualFold(b, "output"):
			valEnd, ok = walkContentAt(b, valStart, f, depth+1)
		default:
			valEnd, ok = wire.SkipJSONValue(b, valStart)
		}
		if !ok {
			return 0, false
		}
		pos = wire.SkipJSONSpace(b, valEnd)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ',' {
			pos = wire.SkipJSONSpace(b, pos+1)
			continue
		}
		if b[pos] == '}' {
			if isToolSearch && hasNonEmptyTools {
				f.HasTools = true
			}
			if tr != nil && tr.enabled {
				trackResponsesItem(b, tr, typeSpan, roleSpan, contentSpan, contentHasTxt)
			}
			return pos + 1, true
		}
		return 0, false
	}
}

func trackResponsesItem(b []byte, tr *lastUserTracker, typeSpan, roleSpan, contentSpan wire.Span, contentHasTxt bool) {
	var typRaw, roleRaw []byte
	if typeSpan.End > typeSpan.Start {
		typRaw = b[typeSpan.Start:typeSpan.End]
	}
	if roleSpan.End > roleSpan.Start {
		roleRaw = b[roleSpan.Start:roleSpan.End]
	}

	isAssistantRole := len(roleRaw) > 0 && wire.JSONStringEquals(roleRaw, "assistant")
	isSystemOrDev := len(roleRaw) > 0 && (wire.JSONStringEquals(roleRaw, "system") || wire.JSONStringEquals(roleRaw, "developer"))
	isMsgType := len(typRaw) == 0 && len(roleRaw) > 0 || (len(typRaw) > 0 && wire.JSONStringEquals(typRaw, "message"))
	isAgentMsg := len(typRaw) > 0 && wire.JSONStringEquals(typRaw, "agent_message")
	isFuncCall := len(typRaw) > 0 && (wire.JSONStringEquals(typRaw, "function_call") ||
		wire.JSONStringEquals(typRaw, "custom_tool_call") ||
		wire.JSONStringEquals(typRaw, "tool_search_call") ||
		wire.JSONStringEquals(typRaw, "reasoning"))
	isToolOutput := len(typRaw) > 0 && (wire.JSONStringEquals(typRaw, "function_call_output") ||
		wire.JSONStringEquals(typRaw, "custom_tool_call_output") ||
		wire.JSONStringEquals(typRaw, "tool_search_output"))

	if isAssistantRole || isFuncCall || isToolOutput {
		tr.replied = true
	}

	switch {
	case isMsgType:
		if isAssistantRole {
			tr.flushResponsesRun()
			return
		}
		if isSystemOrDev {
			if tr.replied && contentHasTxt && contentSpan.End > contentSpan.Start {
				tr.curRun = append(tr.curRun, lastUserRef{span: contentSpan, isReminder: true})
			}
			return
		}
		if contentHasTxt && contentSpan.End > contentSpan.Start {
			tr.curRun = append(tr.curRun, lastUserRef{span: contentSpan})
		}
	case isAgentMsg:
		if contentHasTxt && contentSpan.End > contentSpan.Start {
			tr.curRun = append(tr.curRun, lastUserRef{span: contentSpan})
		}
	case isFuncCall:
		tr.flushResponsesRun()
	}
}

func walkContentAt(b []byte, pos int, f *Features, depth int) (int, bool) {
	return walkContentAtTrack("", b, pos, f, depth, false, nil)
}

func walkContentAtTrack(proto wire.Protocol, b []byte, pos int, f *Features, depth int, trackText bool, hasText *bool) (int, bool) {
	if depth >= maxFeatureWalkDepth || pos >= len(b) {
		return wire.SkipJSONValue(b, pos)
	}
	switch b[pos] {
	case '"':
		end, dlen, ok := wire.ScanJSONStringDecodedLen(b, pos)
		if !ok {
			return 0, false
		}
		f.MessageChars += dlen
		if trackText && hasText != nil && dlen > 0 {
			*hasText = true
		}
		return end, true
	case '[':
		n := len(b)
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ']' {
			return pos + 1, true
		}
		for {
			var ok bool
			pos, ok = walkContentAtTrack(proto, b, pos, f, depth+1, trackText, hasText)
			if !ok {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, pos)
			if pos >= n {
				return 0, false
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				continue
			}
			if b[pos] == ']' {
				return pos + 1, true
			}
			return 0, false
		}
	case '{':
		n := len(b)
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return 0, false
		}
		if b[pos] == '}' {
			return pos + 1, true
		}
		var (
			blkTypeRaw  []byte
			blkTextLen  int
			blkDocIsTxt bool
			blkDocLen   int
		)
		for {
			keyStart := pos
			keyEnd, hasEsc, hasNonASCII, valid := wire.ScanJSONStringMeta(b, pos)
			if !valid {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, keyEnd)
			if pos >= n || b[pos] != ':' {
				return 0, false
			}
			valStart := wire.SkipJSONSpace(b, pos+1)
			if valStart >= n {
				return 0, false
			}
			kf := wire.TopLevelField{
				KeyStart:    keyStart,
				KeyEnd:      keyEnd,
				HasEscape:   hasEsc,
				HasNonASCII: hasNonASCII,
			}
			var valEnd int
			var ok bool
			switch {
			case kf.KeyEqualFold(b, "type"):
				valEnd, ok = wire.SkipJSONValue(b, valStart)
				if ok && b[valStart] == '"' {
					rawType := b[valStart:valEnd]
					blkTypeRaw = rawType
					if isImageContentType(rawType) {
						f.HasImages = true
					}
				}
			case kf.KeyEqualFold(b, "image_url"):
				valEnd, ok = wire.SkipJSONValue(b, valStart)
				if ok && !bytes.Equal(b[valStart:valEnd], nullLiteral) {
					f.HasImages = true
				}
			case kf.KeyEqualFold(b, "text"):
				if b[valStart] == '"' {
					var dlen int
					valEnd, dlen, ok = wire.ScanJSONStringDecodedLen(b, valStart)
					if ok {
						f.MessageChars += dlen
						blkTextLen = dlen
					}
				} else {
					valEnd, ok = wire.SkipJSONValue(b, valStart)
				}
			case kf.KeyEqualFold(b, "source"):
				valEnd, ok = walkSourceAtTrack(b, valStart, f, depth+1, trackText && proto == wire.Anthropic, &blkDocIsTxt, &blkDocLen)
			case kf.KeyEqualFold(b, "content"), kf.KeyEqualFold(b, "output"):
				valEnd, ok = walkContentAt(b, valStart, f, depth+1)
			default:
				valEnd, ok = wire.SkipJSONValue(b, valStart)
			}
			if !ok {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, valEnd)
			if pos >= n {
				return 0, false
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				continue
			}
			if b[pos] == '}' {
				if trackText && hasText != nil && !*hasText {
					switch proto {
					case wire.Anthropic:
						if blkTextLen > 0 && wire.JSONStringEquals(blkTypeRaw, "text") {
							*hasText = true
						} else if blkDocIsTxt && blkDocLen > 0 && wire.JSONStringEquals(blkTypeRaw, "document") {
							*hasText = true
						}
					case wire.Chat:
						if blkTextLen > 0 && wire.JSONStringEquals(blkTypeRaw, "text") {
							*hasText = true
						}
					case wire.Responses:
						if blkTextLen > 0 && (wire.JSONStringEquals(blkTypeRaw, "input_text") ||
							wire.JSONStringEquals(blkTypeRaw, "output_text") ||
							wire.JSONStringEquals(blkTypeRaw, "text")) {
							*hasText = true
						}
					}
				}
				return pos + 1, true
			}
			return 0, false
		}
	default:
		return wire.SkipJSONValue(b, pos)
	}
}

func walkSourceAt(b []byte, pos int, f *Features, depth int) (int, bool) {
	return walkSourceAtTrack(b, pos, f, depth, false, nil, nil)
}

func walkSourceAtTrack(b []byte, pos int, f *Features, depth int, trackDoc bool, isTextType *bool, dataLen *int) (int, bool) {
	if depth >= maxFeatureWalkDepth || pos >= len(b) || b[pos] != '{' {
		return wire.SkipJSONValue(b, pos)
	}
	n := len(b)
	pos = wire.SkipJSONSpace(b, pos+1)
	if pos >= n {
		return 0, false
	}
	if b[pos] == '}' {
		return pos + 1, true
	}
	skipData := false
	srcTypeText := false
	pendingDataChars := 0

	for {
		keyStart := pos
		keyEnd, hasEsc, hasNonASCII, valid := wire.ScanJSONStringMeta(b, pos)
		if !valid {
			return 0, false
		}
		pos = wire.SkipJSONSpace(b, keyEnd)
		if pos >= n || b[pos] != ':' {
			return 0, false
		}
		valStart := wire.SkipJSONSpace(b, pos+1)
		if valStart >= n {
			return 0, false
		}
		kf := wire.TopLevelField{
			KeyStart:    keyStart,
			KeyEnd:      keyEnd,
			HasEscape:   hasEsc,
			HasNonASCII: hasNonASCII,
		}
		var valEnd int
		var ok bool
		switch {
		case kf.KeyEqualFold(b, "type"):
			valEnd, ok = wire.SkipJSONValue(b, valStart)
			if ok && b[valStart] == '"' {
				rawType := b[valStart:valEnd]
				skipData = wire.JSONStringEqualFold(rawType, "base64") || wire.JSONStringEqualFold(rawType, "url")
				if trackDoc && wire.JSONStringEquals(rawType, "text") {
					srcTypeText = true
				}
			}
		case kf.KeyEqualFold(b, "data"):
			if b[valStart] == '"' {
				var dlen int
				valEnd, dlen, ok = wire.ScanJSONStringDecodedLen(b, valStart)
				if ok {
					pendingDataChars += dlen
				}
			} else {
				valEnd, ok = wire.SkipJSONValue(b, valStart)
			}
		case kf.KeyEqualFold(b, "text"):
			if b[valStart] == '"' {
				var dlen int
				valEnd, dlen, ok = wire.ScanJSONStringDecodedLen(b, valStart)
				if ok {
					f.MessageChars += dlen
				}
			} else {
				valEnd, ok = wire.SkipJSONValue(b, valStart)
			}
		case kf.KeyEqualFold(b, "content"):
			valEnd, ok = walkContentAt(b, valStart, f, depth+1)
		default:
			valEnd, ok = wire.SkipJSONValue(b, valStart)
		}
		if !ok {
			return 0, false
		}
		pos = wire.SkipJSONSpace(b, valEnd)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ',' {
			pos = wire.SkipJSONSpace(b, pos+1)
			continue
		}
		if b[pos] == '}' {
			if !skipData {
				f.MessageChars += pendingDataChars
			}
			if trackDoc && srcTypeText && pendingDataChars > 0 {
				if isTextType != nil {
					*isTextType = true
				}
				if dataLen != nil {
					*dataLen = pendingDataChars
				}
			}
			return pos + 1, true
		}
		return 0, false
	}
}

func walkGeminiContentsAt(b []byte, pos int, f *Features, tr *lastUserTracker, depth int) (int, bool) {
	if depth >= maxFeatureWalkDepth || pos >= len(b) || b[pos] != '[' {
		return walkGeminiContentAt(b, pos, f, nil, depth)
	}
	n := len(b)
	pos = wire.SkipJSONSpace(b, pos+1)
	if pos >= n {
		return 0, false
	}
	if b[pos] == ']' {
		return pos + 1, true
	}
	for {
		if tr == nil || !tr.enabled || b[pos] != '{' {
			var ok bool
			pos, ok = walkGeminiContentAt(b, pos, f, nil, depth+1)
			if !ok {
				return 0, false
			}
		} else {
			var ok bool
			pos, ok = walkGeminiTurnObjAt(b, pos, f, tr, depth+1)
			if !ok {
				return 0, false
			}
		}
		pos = wire.SkipJSONSpace(b, pos)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ',' {
			pos = wire.SkipJSONSpace(b, pos+1)
			continue
		}
		if b[pos] == ']' {
			return pos + 1, true
		}
		return 0, false
	}
}

func walkGeminiTurnObjAt(b []byte, pos int, f *Features, tr *lastUserTracker, depth int) (int, bool) {
	n := len(b)
	pos = wire.SkipJSONSpace(b, pos+1)
	if pos >= n {
		return 0, false
	}
	if b[pos] == '}' {
		return pos + 1, true
	}
	isModel := false
	hasUserText := false
	var partsSpan wire.Span

	for {
		keyStart := pos
		keyEnd, hasEsc, hasNonASCII, valid := wire.ScanJSONStringMeta(b, pos)
		if !valid {
			return 0, false
		}
		pos = wire.SkipJSONSpace(b, keyEnd)
		if pos >= n || b[pos] != ':' {
			return 0, false
		}
		valStart := wire.SkipJSONSpace(b, pos+1)
		if valStart >= n {
			return 0, false
		}
		kf := wire.TopLevelField{
			KeyStart:    keyStart,
			KeyEnd:      keyEnd,
			HasEscape:   hasEsc,
			HasNonASCII: hasNonASCII,
		}
		var valEnd int
		var ok bool
		switch {
		case kf.KeyEqualFold(b, "role"):
			valEnd, ok = wire.SkipJSONValue(b, valStart)
			if ok && (wire.JSONStringEquals(b[valStart:valEnd], "model") || wire.JSONStringEquals(b[valStart:valEnd], "assistant")) {
				isModel = true
			}
		case kf.KeyEqualFold(b, "parts"):
			var foundTxt bool
			valEnd, ok = walkGeminiContentAt(b, valStart, f, &foundTxt, depth+1)
			if ok {
				partsSpan = wire.Span{Start: valStart, End: valEnd}
				hasUserText = foundTxt
			}
		case kf.KeyEqualFold(b, "inlinedata"), kf.KeyEqualFold(b, "inline_data"),
			kf.KeyEqualFold(b, "filedata"), kf.KeyEqualFold(b, "file_data"):
			valEnd, ok = wire.SkipJSONValue(b, valStart)
			if ok && !bytes.Equal(b[valStart:valEnd], nullLiteral) {
				f.HasImages = true
			}
		case kf.KeyEqualFold(b, "text"):
			if b[valStart] == '"' {
				var dlen int
				valEnd, dlen, ok = wire.ScanJSONStringDecodedLen(b, valStart)
				if ok {
					f.MessageChars += dlen
				}
			} else {
				valEnd, ok = wire.SkipJSONValue(b, valStart)
			}
		case kf.KeyEqualFold(b, "functionresponse"), kf.KeyEqualFold(b, "function_response"):
			valEnd, ok = walkGeminiContentAt(b, valStart, f, nil, depth+1)
		default:
			valEnd, ok = wire.SkipJSONValue(b, valStart)
		}
		if !ok {
			return 0, false
		}
		pos = wire.SkipJSONSpace(b, valEnd)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ',' {
			pos = wire.SkipJSONSpace(b, pos+1)
			continue
		}
		if b[pos] == '}' {
			if !isModel && hasUserText && partsSpan.End > partsSpan.Start {
				tr.singleSpan = partsSpan
			}
			return pos + 1, true
		}
		return 0, false
	}
}

func walkGeminiContentAt(b []byte, pos int, f *Features, hasPlainText *bool, depth int) (int, bool) {
	if depth >= maxFeatureWalkDepth || pos >= len(b) {
		return wire.SkipJSONValue(b, pos)
	}
	switch b[pos] {
	case '"':
		end, dlen, ok := wire.ScanJSONStringDecodedLen(b, pos)
		if !ok {
			return 0, false
		}
		f.MessageChars += dlen
		return end, true
	case '[':
		n := len(b)
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ']' {
			return pos + 1, true
		}
		for {
			var ok bool
			pos, ok = walkGeminiContentAt(b, pos, f, hasPlainText, depth+1)
			if !ok {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, pos)
			if pos >= n {
				return 0, false
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				continue
			}
			if b[pos] == ']' {
				return pos + 1, true
			}
			return 0, false
		}
	case '{':
		n := len(b)
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return 0, false
		}
		if b[pos] == '}' {
			return pos + 1, true
		}
		isThought := false
		partTextLen := 0
		for {
			keyStart := pos
			keyEnd, hasEsc, hasNonASCII, valid := wire.ScanJSONStringMeta(b, pos)
			if !valid {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, keyEnd)
			if pos >= n || b[pos] != ':' {
				return 0, false
			}
			valStart := wire.SkipJSONSpace(b, pos+1)
			if valStart >= n {
				return 0, false
			}
			kf := wire.TopLevelField{
				KeyStart:    keyStart,
				KeyEnd:      keyEnd,
				HasEscape:   hasEsc,
				HasNonASCII: hasNonASCII,
			}
			var valEnd int
			var ok bool
			switch {
			case kf.KeyEqualFold(b, "inlinedata"), kf.KeyEqualFold(b, "inline_data"),
				kf.KeyEqualFold(b, "filedata"), kf.KeyEqualFold(b, "file_data"):
				valEnd, ok = wire.SkipJSONValue(b, valStart)
				if ok && !bytes.Equal(b[valStart:valEnd], nullLiteral) {
					f.HasImages = true
				}
			case kf.KeyEqualFold(b, "thought"):
				valEnd, ok = wire.SkipJSONValue(b, valStart)
				if ok && bytes.Equal(b[valStart:valEnd], []byte("true")) {
					isThought = true
				}
			case kf.KeyEqualFold(b, "text"):
				if b[valStart] == '"' {
					var dlen int
					valEnd, dlen, ok = wire.ScanJSONStringDecodedLen(b, valStart)
					if ok {
						f.MessageChars += dlen
						partTextLen = dlen
					}
				} else {
					valEnd, ok = wire.SkipJSONValue(b, valStart)
				}
			case kf.KeyEqualFold(b, "parts"):
				valEnd, ok = walkGeminiContentAt(b, valStart, f, hasPlainText, depth+1)
			case kf.KeyEqualFold(b, "functionresponse"), kf.KeyEqualFold(b, "function_response"):
				valEnd, ok = walkGeminiContentAt(b, valStart, f, nil, depth+1)
			default:
				valEnd, ok = wire.SkipJSONValue(b, valStart)
			}
			if !ok {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, valEnd)
			if pos >= n {
				return 0, false
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				continue
			}
			if b[pos] == '}' {
				if hasPlainText != nil && !isThought && partTextLen > 0 {
					*hasPlainText = true
				}
				return pos + 1, true
			}
			return 0, false
		}
	default:
		return wire.SkipJSONValue(b, pos)
	}
}

func isImageContentType(raw []byte) bool {
	return wire.JSONStringEqualFold(raw, "image") ||
		wire.JSONStringEqualFold(raw, "image_url") ||
		wire.JSONStringEqualFold(raw, "input_image") ||
		wire.JSONStringEqualFold(raw, "file") ||
		wire.JSONStringEqualFold(raw, "input_file") ||
		wire.JSONStringEqualFold(raw, "document") ||
		wire.JSONStringEqualFold(raw, "input_audio")
}

func decodeLastUserText(proto wire.Protocol, src []byte, tr *lastUserTracker) string {
	var b strings.Builder
	writeChunk := func(raw []byte) {
		if len(raw) <= 2 {
			return
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		appendUnescapedToBuilder(&b, raw, 0)
	}

	switch proto {
	case wire.Responses:
		if len(tr.bestRun) == 0 {
			return ""
		}
		for _, ref := range tr.bestRun {
			raw := src[ref.span.Start:ref.span.End]
			if ref.isReminder {
				var rem strings.Builder
				decodeContentTextInto(proto, raw, func(sRaw []byte) {
					if len(sRaw) <= 2 {
						return
					}
					if rem.Len() > 0 {
						rem.WriteByte('\n')
					}
					appendUnescapedToBuilder(&rem, sRaw, 0)
				})
				if rem.Len() > 0 {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString("<system-reminder>\n")
					b.WriteString(rem.String())
					b.WriteString("\n</system-reminder>")
				}
				continue
			}
			decodeContentTextInto(proto, raw, writeChunk)
		}
		return b.String()

	case wire.Gemini:
		if tr.singleSpan.End <= tr.singleSpan.Start {
			return ""
		}
		raw := src[tr.singleSpan.Start:tr.singleSpan.End]
		wire.VisitArraySpans(raw, func(start, end int) bool {
			elem := raw[start:end]
			if len(elem) == 0 || elem[0] != '{' {
				return true
			}
			isThought := false
			var textRaw []byte
			wire.VisitObjectFields(elem, func(f wire.TopLevelField) bool {
				switch {
				case f.KeyEquals(elem, "thought"):
					if bytes.Equal(f.ValRaw(elem), []byte("true")) {
						isThought = true
					}
				case f.KeyEquals(elem, "text"):
					val := f.ValRaw(elem)
					if len(val) > 0 && val[0] == '"' {
						textRaw = val
					}
				}
				return true
			})
			if !isThought && len(textRaw) > 2 {
				writeChunk(textRaw)
			}
			return true
		})
		return b.String()

	default:
		if tr.singleSpan.End <= tr.singleSpan.Start {
			return ""
		}
		decodeContentTextInto(proto, src[tr.singleSpan.Start:tr.singleSpan.End], writeChunk)
		return b.String()
	}
}

func decodeContentTextInto(proto wire.Protocol, raw []byte, emit func(jsonStrRaw []byte)) {
	if len(raw) == 0 {
		return
	}
	switch raw[0] {
	case '"':
		emit(raw)
	case '[':
		wire.VisitArraySpans(raw, func(start, end int) bool {
			elem := raw[start:end]
			if len(elem) == 0 || elem[0] != '{' {
				return true
			}
			var typRaw, textRaw, srcRaw []byte
			wire.VisitObjectFields(elem, func(f wire.TopLevelField) bool {
				switch {
				case f.KeyEqualFold(elem, "type"):
					if val := f.ValRaw(elem); len(val) > 0 && val[0] == '"' {
						typRaw = val
					}
				case f.KeyEqualFold(elem, "text"):
					if val := f.ValRaw(elem); len(val) > 0 && val[0] == '"' {
						textRaw = val
					}
				case proto == wire.Anthropic && f.KeyEqualFold(elem, "source"):
					if val := f.ValRaw(elem); len(val) > 0 && val[0] == '{' {
						srcRaw = val
					}
				}
				return true
			})
			switch proto {
			case wire.Anthropic:
				if wire.JSONStringEquals(typRaw, "text") && len(textRaw) > 2 {
					emit(textRaw)
				} else if wire.JSONStringEquals(typRaw, "document") && len(srcRaw) > 0 {
					var sType, sData []byte
					wire.VisitObjectFields(srcRaw, func(sf wire.TopLevelField) bool {
						if sf.KeyEqualFold(srcRaw, "type") {
							sType = sf.ValRaw(srcRaw)
						} else if sf.KeyEqualFold(srcRaw, "data") {
							sData = sf.ValRaw(srcRaw)
						}
						return true
					})
					if wire.JSONStringEquals(sType, "text") && len(sData) > 2 {
						emit(sData)
					}
				}
			case wire.Chat:
				if wire.JSONStringEquals(typRaw, "text") && len(textRaw) > 2 {
					emit(textRaw)
				}
			case wire.Responses:
				if (wire.JSONStringEquals(typRaw, "input_text") ||
					wire.JSONStringEquals(typRaw, "output_text") ||
					wire.JSONStringEquals(typRaw, "text")) && len(textRaw) > 2 {
					emit(textRaw)
				}
			}
			return true
		})
	}
}

func appendUnescapedToBuilder(b *strings.Builder, raw []byte, maxBytes int) {
	if wire.WriteUnescapedJSONString(b, raw, maxBytes) {
		return
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if maxBytes > 0 {
			rem := maxBytes - b.Len()
			if len(s) > rem {
				s = s[:rem]
			}
		}
		b.WriteString(s)
	}
}
