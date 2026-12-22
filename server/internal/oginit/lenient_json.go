package oginit

import (
	"bytes"
	"encoding/json"
	"errors"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

func normalizeLenientJSON(input []byte) ([]byte, error) {
	noBOM := bytes.TrimPrefix(input, utf8BOM)
	noComments, err := stripLenientJSONComments(noBOM)
	if err != nil {
		return nil, err
	}
	return stripLenientJSONTrailingCommas(noComments), nil
}

func stripLenientJSONComments(input []byte) ([]byte, error) {
	out := make([]byte, 0, len(input))
	inString := false
	escaped := false
	for i := 0; i < len(input); i++ {
		b := input[i]
		if inString {
			out = append(out, b)
			if escaped {
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == '"' {
				inString = false
			}
			continue
		}
		if b == '"' {
			inString = true
			out = append(out, b)
			continue
		}
		if b == '/' && i+1 < len(input) {
			next := input[i+1]
			if next == '/' {
				out = append(out, ' ')
				i += 2
				for i < len(input) && input[i] != '\n' && input[i] != '\r' {
					i++
				}
				i--
				continue
			}
			if next == '*' {
				closed := false
				for j := i + 2; j+1 < len(input); j++ {
					if input[j] == '*' && input[j+1] == '/' {
						i = j + 1
						closed = true
						break
					}
				}
				if !closed {
					return nil, errors.New("unterminated block comment in JSON")
				}
				out = append(out, ' ')
				continue
			}
		}
		out = append(out, b)
	}
	return out, nil
}

func stripLenientJSONTrailingCommas(input []byte) []byte {
	out := make([]byte, 0, len(input))
	inString := false
	escaped := false
	var prevNonWS byte
	for i := 0; i < len(input); i++ {
		b := input[i]
		if inString {
			out = append(out, b)
			if escaped {
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == '"' {
				inString = false
				prevNonWS = '"'
			}
			continue
		}
		if b == '"' {
			inString = true
			out = append(out, b)
			continue
		}
		if b == ',' {
			if prevNonWS != 0 && prevNonWS != '{' && prevNonWS != '[' && prevNonWS != ',' {
				j := i + 1
				for j < len(input) && isJSONWhitespace(input[j]) {
					j++
				}
				if j < len(input) && (input[j] == '}' || input[j] == ']') {
					continue
				}
			}
			out = append(out, b)
			prevNonWS = ','
			continue
		}
		out = append(out, b)
		if !isJSONWhitespace(b) {
			prevNonWS = b
		}
	}
	return out
}

func isJSONWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func unmarshalLenientJSON(raw []byte, dst any) error {
	normalized, err := normalizeLenientJSON(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(normalized, dst)
}
