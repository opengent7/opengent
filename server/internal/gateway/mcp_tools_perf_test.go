package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"strings"
	"testing"
)

func refParseStrictJSONObject(raw []byte) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	out := make(map[string]json.RawMessage, 8)
	seenFold := make(map[string]bool, 8)
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := kTok.(string)
		if !ok {
			return nil, false
		}
		lower := strings.ToLower(key)
		switch lower {
		case "method", "params", "name", "id":
			if key != lower || seenFold[lower] {
				return nil, false
			}
		}
		if _, dup := out[key]; dup {
			return nil, false
		}
		seenFold[lower] = true
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, false
		}
		out[key] = val
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return out, true
}

func refInspectMCPRequestBody(body []byte, disabled []string) (blocked bool, blockedID json.RawMessage, isToolsList bool, invalid bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return false, nil, false, false
	}
	checkOne := func(raw []byte) (bool, json.RawMessage, bool, bool) {
		obj, ok := refParseStrictJSONObject(raw)
		if !ok {
			return false, nil, false, true
		}
		var method string
		if mRaw, hasMethod := obj["method"]; hasMethod {
			if err := json.Unmarshal(mRaw, &method); err != nil {
				return false, nil, false, true
			}
		}
		switch method {
		case "tools/list":
			return false, nil, true, false
		case "tools/call":
			pRaw, hasParams := obj["params"]
			if !hasParams {
				return false, nil, false, true
			}
			paramsObj, ok := refParseStrictJSONObject(pRaw)
			if !ok {
				return false, nil, false, true
			}
			nRaw, hasName := paramsObj["name"]
			if !hasName {
				return false, nil, false, true
			}
			var toolName string
			if err := json.Unmarshal(nRaw, &toolName); err != nil {
				return false, nil, false, true
			}
			if isMCPToolDisabled(disabled, strings.TrimSpace(toolName)) {
				return true, obj["id"], false, false
			}
		}
		return false, nil, false, false
	}
	if trimmed[0] == '[' {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		tok, err := dec.Token()
		if err != nil || tok != json.Delim('[') {
			return false, nil, false, true
		}
		for dec.More() {
			var item json.RawMessage
			if err := dec.Decode(&item); err != nil {
				return false, nil, false, true
			}
			b, id, list, inv := checkOne(item)
			if inv {
				return false, nil, false, true
			}
			if b {
				return true, id, false, false
			}
			if list {
				isToolsList = true
			}
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim(']') {
			return false, nil, false, true
		}
		if _, err := dec.Token(); err != io.EOF {
			return false, nil, false, true
		}
		return false, nil, isToolsList, false
	}
	return checkOne(trimmed)
}

func refFilterMCPToolsListObject(raw []byte, disabled []string) ([]byte, bool) {
	if len(disabled) == 0 || len(bytes.TrimSpace(raw)) == 0 {
		return raw, false
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return raw, false
	}
	resRaw, ok := root["result"]
	if !ok {
		return raw, false
	}
	var res map[string]json.RawMessage
	if err := json.Unmarshal(resRaw, &res); err != nil {
		return raw, false
	}
	toolsRaw, ok := res["tools"]
	if !ok {
		return raw, false
	}
	var tools []json.RawMessage
	if err := json.Unmarshal(toolsRaw, &tools); err != nil {
		return raw, false
	}
	kept := make([]json.RawMessage, 0, len(tools))
	changed := false
	for _, tRaw := range tools {
		var meta struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(tRaw, &meta) == nil && isMCPToolDisabled(disabled, strings.TrimSpace(meta.Name)) {
			changed = true
			continue
		}
		kept = append(kept, tRaw)
	}
	if !changed {
		return raw, false
	}
	encodedTools, err := json.Marshal(kept)
	if err != nil {
		return raw, false
	}
	res["tools"] = encodedTools
	encodedRes, err := json.Marshal(res)
	if err != nil {
		return raw, false
	}
	root["result"] = encodedRes
	out, err := json.Marshal(root)
	if err != nil {
		return raw, false
	}
	return out, true
}

func refFilterMCPToolsListJSON(body []byte, disabled []string) ([]byte, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || len(disabled) == 0 {
		return body, false
	}
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			return body, false
		}
		anyChanged := false
		for i, item := range batch {
			if next, changed := refFilterMCPToolsListObject(item, disabled); changed {
				batch[i] = next
				anyChanged = true
			}
		}
		if !anyChanged {
			return body, false
		}
		out, err := json.Marshal(batch)
		if err != nil {
			return body, false
		}
		return out, true
	}
	return refFilterMCPToolsListObject(trimmed, disabled)
}

func TestAddBoundedMCPCapBoundaries(t *testing.T) {
	if got := addBoundedMCPCap(10, math.MaxInt, 1024); got != 1024 {
		t.Fatalf("got %d, want 1024", got)
	}
	if got := addBoundedMCPCap(-5, 10, 100); got != 10 {
		t.Fatalf("got %d, want 10", got)
	}
	if got := addBoundedMCPCap(50, -5, 100); got != 50 {
		t.Fatalf("got %d, want 50", got)
	}
	if got := addBoundedMCPCap(50, 10, 0); got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestInspectMCPRequestBodyStrictBoundaryMatrix(t *testing.T) {
	disabled := []string{"delete_issue", "drop_db"}
	manyKeysValid := func(n int) string {
		var sb strings.Builder
		sb.WriteString(`{"method":"tools/call","id":77,"params":{"name":"delete_issue"`)
		for i := range n {
			fmt.Fprintf(&sb, `,"k_%02d":%d`, i, i)
		}
		sb.WriteString(`}`)
		for i := range n {
			fmt.Fprintf(&sb, `,"r_%02d":%d`, i, i)
		}
		sb.WriteString(`}`)
		return sb.String()
	}
	manyKeysDupRoot := func(n int) string {
		var sb strings.Builder
		sb.WriteString(`{"method":"ping"`)
		for i := range n {
			fmt.Fprintf(&sb, `,"r_%02d":%d`, i, i)
		}
		sb.WriteString(`,"r_00":999}`)
		return sb.String()
	}
	manyKeysDupParams := func(n int) string {
		var sb strings.Builder
		sb.WriteString(`{"method":"tools/call","params":{"name":"delete_issue"`)
		for i := range n {
			fmt.Fprintf(&sb, `,"k_%02d":%d`, i, i)
		}
		sb.WriteString(`,"k_19":999}}`)
		return sb.String()
	}

	deepNested := `{"method":"tools/call","id":1,"params":{"name":"ok","arguments":` +
		strings.Repeat("[", 10050) + strings.Repeat("]", 10050) + `}}`
	huge2MBAllowed := string(buildBenchToolCallBody("allowed_tool", 2<<20))
	huge2MBDenied := string(buildBenchToolCallBody("delete_issue", 2<<20))
	huge2MBInvalidTail := huge2MBAllowed[:len(huge2MBAllowed)-4] + `,BAD}}}`

	cases := []struct {
		name string
		body string
	}{
		{name: "empty", body: ""},
		{name: "spaces_only", body: "   \t\r\n  "},
		{name: "empty_object", body: `{}`},
		{name: "simple_ping", body: `{"jsonrpc":"2.0","id":1,"method":"ping"}`},
		{name: "tools_list", body: `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`},
		{name: "tools_list_non_strict_params", body: `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"NAME":"x","a":1,"a":2}}`},
		{name: "tools_list_no_params", body: `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`},
		{name: "tools_call_allowed", body: `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_issues","arguments":{"a":1}}}`},
		{name: "tools_call_denied_int_id", body: `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"delete_issue","arguments":{}}}`},
		{name: "tools_call_denied_str_id", body: `{"jsonrpc":"2.0","id":"req-9","method":"tools/call","params":{"name":"delete_issue","arguments":{}}}`},
		{name: "tools_call_denied_null_id", body: `{"jsonrpc":"2.0","id":null,"method":"tools/call","params":{"name":"delete_issue"}}`},
		{name: "tools_call_denied_no_id", body: `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"delete_issue"}}`},
		{name: "tools_call_denied_padded_name", body: `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"  delete_issue \t "}}`},
		{name: "tools_call_params_before_method", body: `{"params":{"name":"delete_issue","arguments":{"x":[1,2,3]}},"id":11,"method":"tools/call"}`},
		{name: "tools_call_method_null", body: `{"jsonrpc":"2.0","id":5,"method":null,"params":{"name":"delete_issue"}}`},
		{name: "tools_call_name_null", body: `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":null}}`},
		{name: "method_non_string_number", body: `{"method":123}`},
		{name: "method_non_string_bool", body: `{"method":true}`},
		{name: "method_non_string_obj", body: `{"method":{}}`},
		{name: "tools_call_missing_params", body: `{"method":"tools/call"}`},
		{name: "tools_call_params_null", body: `{"method":"tools/call","params":null}`},
		{name: "tools_call_params_array", body: `{"method":"tools/call","params":[]}`},
		{name: "tools_call_params_string", body: `{"method":"tools/call","params":"bad"}`},
		{name: "tools_call_missing_name", body: `{"method":"tools/call","params":{"arguments":{}}}`},
		{name: "tools_call_name_number", body: `{"method":"tools/call","params":{"name":123}}`},
		{name: "tools_call_name_obj", body: `{"method":"tools/call","params":{"name":{}}}`},
		{name: "dup_root_exact_method", body: `{"method":"ping","method":"tools/call"}`},
		{name: "dup_root_exact_params", body: `{"method":"tools/call","params":{"name":"ok"},"params":{"name":"delete_issue"}}`},
		{name: "dup_root_exact_id", body: `{"id":1,"id":2,"method":"ping"}`},
		{name: "dup_root_exact_noncanon", body: `{"method":"ping","foo":1,"foo":2}`},
		{name: "root_noncanon_case_diff_allowed", body: `{"method":"ping","foo":1,"FOO":2}`},
		{name: "params_noncanon_case_diff_allowed", body: `{"method":"tools/call","id":1,"params":{"name":"delete_issue","arg":1,"ARG":2}}`},
		{name: "root_case_fold_Method", body: `{"Method":"tools/call","params":{"name":"delete_issue"}}`},
		{name: "root_case_fold_METHOD", body: `{"METHOD":"ping"}`},
		{name: "root_case_fold_Params", body: `{"method":"tools/call","Params":{"name":"delete_issue"}}`},
		{name: "root_case_fold_Name", body: `{"method":"ping","Name":"x"}`},
		{name: "root_case_fold_ID", body: `{"ID":1,"method":"ping"}`},
		{name: "root_case_fold_Id", body: `{"Id":1,"method":"ping"}`},
		{name: "params_case_fold_NAME", body: `{"method":"tools/call","params":{"name":"delete_issue","NAME":"list_issues"}}`},
		{name: "params_case_fold_Name_only", body: `{"method":"tools/call","params":{"Name":"delete_issue"}}`},
		{name: "params_case_fold_ID", body: `{"method":"tools/call","params":{"name":"list_issues","ID":1}}`},
		{name: "params_dup_exact_name", body: `{"method":"tools/call","params":{"name":"list_issues","name":"delete_issue"}}`},
		{name: "params_dup_exact_noncanon", body: `{"method":"tools/call","params":{"name":"delete_issue","x":1,"x":2}}`},
		{name: "non_call_params_non_strict_allowed", body: `{"method":"resources/read","params":{"NAME":"x","x":1,"x":2}}`},
		{name: "unicode_escaped_canonical_keys_and_values", body: `{"\u006dethod":"tools\/call","\u0070arams":{"\u006eame":"\u0064elete_issue"},"\u0069d":7}`},
		{name: "unicode_escaped_tools_list", body: `{"\u006dethod":"\u0074ools\/list"}`},
		{name: "unicode_escaped_uppercase_Method_rejected", body: `{"\u004dethod":"tools/call","params":{"name":"delete_issue"}}`},
		{name: "unicode_escaped_uppercase_Name_rejected", body: `{"method":"tools/call","params":{"\u004eame":"delete_issue"}}`},
		{name: "unicode_escaped_dup_method", body: `{"method":"ping","\u006dethod":"tools/call"}`},
		{name: "unicode_escaped_dup_noncanon_a", body: `{"foo":1,"\u0066oo":2}`},
		{name: "unicode_escaped_dup_noncanon_b", body: `{"\u0066oo":1,"foo":2}`},
		{name: "invalid_utf8_key_dup", body: "{\"a\xff\":1,\"a\ufffd\":2}"},
		{name: "non_ascii_long_s_key", body: `{"method":"ping","param` + "\u017f" + `":1}`},
		{name: "many_keys_valid_overflow_map", body: manyKeysValid(24)},
		{name: "many_keys_dup_root_overflow_map", body: manyKeysDupRoot(24)},
		{name: "many_keys_dup_params_overflow_map", body: manyKeysDupParams(24)},
		{name: "invalid_arguments_unclosed_str", body: `{"method":"tools/call","params":{"name":"list_issues","arguments":{"a":"unclosed}}}`},
		{name: "invalid_arguments_bad_escape", body: `{"method":"tools/call","params":{"name":"list_issues","arguments":{"a":"\q"}}}`},
		{name: "invalid_arguments_bad_unicode", body: `{"method":"tools/call","params":{"name":"list_issues","arguments":{"a":"\u123g"}}}`},
		{name: "invalid_arguments_ctrl_char", body: "{\"method\":\"tools/call\",\"params\":{\"name\":\"list_issues\",\"arguments\":{\"a\":\"\x01\"}}}"},
		{name: "invalid_arguments_trailing_comma", body: `{"method":"tools/call","params":{"name":"list_issues","arguments":[1,2,]}}`},
		{name: "invalid_arguments_leading_zero_num", body: `{"method":"tools/call","params":{"name":"list_issues","arguments":01}}`},
		{name: "invalid_arguments_bad_exp", body: `{"method":"tools/call","params":{"name":"list_issues","arguments":1e+}}`},
		{name: "invalid_arguments_non_call", body: `{"method":"ping","params":{"arguments":[1,]}}`},
		{name: "trailing_garbage_ping", body: `{"method":"ping"} trailing`},
		{name: "trailing_garbage_blocked_single", body: `{"method":"tools/call","id":1,"params":{"name":"delete_issue"}} trailing`},
		{name: "two_objects_concatenated", body: `{"method":"ping"}{"method":"tools/list"}`},
		{name: "root_trailing_comma", body: `{"method":"ping",}`},
		{name: "non_object_number", body: `123`},
		{name: "non_object_string", body: `"hello"`},
		{name: "non_object_null", body: `null`},
		{name: "batch_empty", body: `[]`},
		{name: "batch_empty_trailing", body: `[] trailing`},
		{name: "batch_allowed_and_tools_list", body: `[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_issues"}},{"jsonrpc":"2.0","id":2,"method":"tools/list"}]`},
		{name: "batch_tools_list_then_blocked", body: `[{"id":1,"method":"tools/list"},{"id":2,"method":"tools/call","params":{"name":"drop_db"}}]`},
		{name: "batch_blocked_then_invalid", body: `[{"id":2,"method":"tools/call","params":{"name":"drop_db"}},{invalid`},
		{name: "batch_allowed_then_invalid", body: `[{"id":1,"method":"ping"},{invalid}]`},
		{name: "batch_non_object_elem", body: `[{"method":"ping"},123]`},
		{name: "batch_trailing_comma", body: `[{"method":"ping"},]`},
		{name: "batch_missing_comma", body: `[{"method":"ping"}{"method":"ping"}]`},
		{name: "batch_trailing_garbage", body: `[{"method":"ping"}] extra`},
		{name: "batch_unclosed", body: `[{"method":"ping"}`},
		{name: "deep_nested_over_limit", body: deepNested},
		{name: "huge_2mb_allowed", body: huge2MBAllowed},
		{name: "huge_2mb_denied", body: huge2MBDenied},
		{name: "huge_2mb_invalid_tail", body: huge2MBInvalidTail},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)
			gotB, gotID, gotList, gotInv := inspectMCPRequestBody(raw, disabled)
			refB, refID, refList, refInv := refInspectMCPRequestBody(raw, disabled)
			if gotB != refB || gotList != refList || gotInv != refInv || !bytes.Equal(bytes.TrimSpace(gotID), bytes.TrimSpace(refID)) {
				t.Fatalf("parity mismatch for %s:\n got=(blocked=%v, id=%q, isToolsList=%v, invalid=%v)\n ref=(blocked=%v, id=%q, isToolsList=%v, invalid=%v)",
					tc.name, gotB, gotID, gotList, gotInv, refB, refID, refList, refInv)
			}
		})
	}
}

func TestFilterMCPToolsListBoundaryMatrix(t *testing.T) {
	smallDisabled := []string{"delete_issue", "drop_db"}
	largeDisabled := buildBenchDisabledTools(20)
	largeDisabled = append(largeDisabled, "delete_issue", "drop_db")

	manyTools := buildBenchToolsListJSON(300, 128<<10)

	cases := []struct {
		name     string
		body     string
		disabled []string
	}{
		{name: "empty", body: "", disabled: smallDisabled},
		{name: "whitespace", body: "   \n\t ", disabled: smallDisabled},
		{name: "empty_disabled", body: `{"result":{"tools":[{"name":"delete_issue"}]}}`, disabled: nil},
		{name: "no_match_small", body: `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"a"},{"name":"b"}]}}`, disabled: smallDisabled},
		{name: "no_match_large_set", body: `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"a"},{"name":"b"}]}}`, disabled: largeDisabled},
		{name: "match_first", body: `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"delete_issue"},{"name":"keep"}]}}`, disabled: smallDisabled},
		{name: "match_last", body: `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"keep"},{"name":"delete_issue"}]}}`, disabled: smallDisabled},
		{name: "match_middle_and_sibling_fields", body: `{"jsonrpc":"2.0","id":"r1","result":{"tools":[{"name":"a"},{"name":"delete_issue","description":"x"},{"name":"b"},{"name":"drop_db"},{"name":"c"}],"nextCursor":"c2"},"meta":{"k":"v"}}`, disabled: largeDisabled},
		{name: "match_all_disabled", body: `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"delete_issue"},{"name":"drop_db"}]}}`, disabled: smallDisabled},
		{name: "empty_tools_array", body: `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`, disabled: smallDisabled},
		{name: "tools_null", body: `{"jsonrpc":"2.0","id":1,"result":{"tools":null}}`, disabled: smallDisabled},
		{name: "tools_object", body: `{"jsonrpc":"2.0","id":1,"result":{"tools":{}}}`, disabled: smallDisabled},
		{name: "result_null", body: `{"jsonrpc":"2.0","id":1,"result":null}`, disabled: smallDisabled},
		{name: "result_array", body: `{"jsonrpc":"2.0","id":1,"result":[]}`, disabled: smallDisabled},
		{name: "missing_result", body: `{"jsonrpc":"2.0","id":1,"error":{"code":-1}}`, disabled: smallDisabled},
		{name: "padded_tool_name", body: `{"result":{"tools":[{"name":"  delete_issue  "},{"name":"keep"}]}}`, disabled: smallDisabled},
		{name: "case_folded_Name_key", body: `{"result":{"tools":[{"Name":"delete_issue"},{"NAME":"drop_db"},{"name":"keep"}]}}`, disabled: smallDisabled},
		{name: "dup_case_folded_name_last_disabled", body: `{"result":{"tools":[{"name":"keep","Name":"delete_issue"},{"name":"ok"}]}}`, disabled: smallDisabled},
		{name: "dup_case_folded_name_last_allowed", body: `{"result":{"tools":[{"Name":"delete_issue","name":"keep"},{"name":"drop_db"}]}}`, disabled: smallDisabled},
		{name: "dup_case_folded_name_invalid_type", body: `{"result":{"tools":[{"name":"delete_issue","Name":123},{"name":"drop_db"}]}}`, disabled: smallDisabled},
		{name: "non_string_and_non_object_tools", body: `{"result":{"tools":[null,123,"str",{"name":123},{"name":null},{"name":"delete_issue"},{"name":"keep"}]}}`, disabled: smallDisabled},
		{name: "unicode_escaped_result_tools_name_value", body: `{"\u0072esult":{"\u0074ools":[{"\u006eame":"\u0064elete_issue"},{"name":"keep"}]}}`, disabled: smallDisabled},
		{name: "unicode_escaped_tool_name_only", body: `{"result":{"tools":[{"name":"\u0064elete_issue"},{"name":"keep"}]}}`, disabled: smallDisabled},
		{name: "dup_result_key_second_kept", body: `{"result":{"tools":[{"name":"delete_issue"}]},"result":{"tools":[{"name":"keep"}]}}`, disabled: smallDisabled},
		{name: "dup_result_key_second_filtered", body: `{"result":{"tools":[{"name":"keep"}]},"result":{"tools":[{"name":"delete_issue"},{"name":"ok"}]}}`, disabled: smallDisabled},
		{name: "dup_tools_key", body: `{"result":{"tools":[{"name":"keep"}],"tools":[{"name":"delete_issue"},{"name":"ok"}]}}`, disabled: smallDisabled},
		{name: "invalid_json_truncated", body: `{"result":{"tools":[{"name":"delete_issue"}`, disabled: smallDisabled},
		{name: "invalid_json_trailing", body: `{"result":{"tools":[{"name":"delete_issue"}]}} garbage`, disabled: smallDisabled},
		{name: "batch_first_changed", body: `[{"id":1,"result":{"tools":[{"name":"delete_issue"},{"name":"keep"}]}},{"id":2,"result":{"ok":true}}]`, disabled: smallDisabled},
		{name: "batch_second_changed", body: `[{"id":1,"result":{"ok":true}},{"id":2,"result":{"tools":[{"name":"drop_db"},{"name":"keep"}]}}]`, disabled: smallDisabled},
		{name: "batch_both_changed", body: `[{"id":1,"result":{"tools":[{"name":"delete_issue"},{"name":"a"}]}},{"id":2,"result":{"tools":[{"name":"drop_db"},{"name":"b"}]}}]`, disabled: largeDisabled},
		{name: "batch_none_changed", body: `[{"id":1,"result":{"tools":[{"name":"a"}]}},{"id":2,"result":{"ok":true}}]`, disabled: largeDisabled},
		{name: "batch_escaped_slow_item", body: `[{"id":1,"result":{"ok":true}},{"id":2,"\u0072esult":{"\u0074ools":[{"name":"delete_issue"},{"name":"keep"}]}}]`, disabled: smallDisabled},
		{name: "batch_empty", body: `[]`, disabled: smallDisabled},
		{name: "batch_invalid", body: `[{"id":1},invalid]`, disabled: smallDisabled},
		{name: "over_256_tools_heap_spill", body: string(manyTools), disabled: largeDisabled},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)
			gotOut, gotChanged := filterMCPToolsListJSON(raw, tc.disabled)
			refOut, refChanged := refFilterMCPToolsListJSON(raw, tc.disabled)
			if gotChanged != refChanged {
				t.Fatalf("changed mismatch: got=%v ref=%v\ngotOut=%s\nrefOut=%s", gotChanged, refChanged, gotOut, refOut)
			}
			if !gotChanged {
				if !bytes.Equal(gotOut, raw) {
					t.Fatalf("unchanged output modified: got=%q want=%q", gotOut, raw)
				}
				return
			}
			var gotVal, refVal any
			if err := json.Unmarshal(gotOut, &gotVal); err != nil {
				t.Fatalf("gotOut is invalid JSON: %v\nraw=%s", err, gotOut)
			}
			if err := json.Unmarshal(refOut, &refVal); err != nil {
				t.Fatalf("refOut is invalid JSON: %v", err)
			}
			if !reflect.DeepEqual(gotVal, refVal) {
				t.Fatalf("semantic JSON mismatch:\ngot=%s\nref=%s", gotOut, refOut)
			}
		})
	}
}

func parseSSEDataEventsForTest(raw []byte) ([]string, error) {
	norm := strings.ReplaceAll(string(raw), "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	lines := strings.Split(norm, "\n")
	var events []string
	var dataLines []string
	flush := func() {
		if len(dataLines) > 0 {
			events = append(events, strings.Join(dataLines, "\n"))
			dataLines = dataLines[:0]
		}
	}
	for _, line := range lines {
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, val, hasColon := strings.Cut(line, ":")
		if !hasColon {
			return nil, fmt.Errorf("invalid SSE line without field prefix: %q", line)
		}
		if field == "data" {
			dataLines = append(dataLines, strings.TrimPrefix(val, " "))
		}
	}
	flush()
	return events, nil
}

func TestSSEToolsListFilterMultilineSpecParsing(t *testing.T) {
	disabled := []string{"delete_issue", "drop_db"}
	cases := []struct {
		name      string
		sse       string
		wantTools []string
	}{
		{
			name: "multiline_object_crlf",
			sse: "event: message\r\n" +
				"data: {\"jsonrpc\":\"2.0\",\"id\":1,\r\n" +
				"data: \"result\":{\r\n" +
				"data: \"tools\":[\r\n" +
				"data: {\"name\":\"delete_issue\",\"description\":\"remove\"},\r\n" +
				"data: {\"name\":\"list_issues\",\"description\":\"list\"}\r\n" +
				"data: ]}}\r\n\r\n",
			wantTools: []string{"list_issues"},
		},
		{
			name: "multiline_batch_lf",
			sse: "event: message\n" +
				"data: [{\n" +
				"data: \"jsonrpc\":\"2.0\",\"id\":2,\n" +
				"data: \"result\":{\"tools\":[{\"name\":\"drop_db\"},{\"name\":\"read_issue\"}]}\n" +
				"data: },{\"jsonrpc\":\"2.0\",\"id\":3,\"result\":{\"ok\":true}}]\n\n",
			wantTools: []string{"read_issue"},
		},
		{
			name: "multiline_pretty_with_escaped_newline_in_description",
			sse: "event: message\n" +
				"data: {\n" +
				"data:   \"jsonrpc\": \"2.0\",\n" +
				"data:   \"id\": 4,\n" +
				"data:   \"result\": {\n" +
				"data:     \"tools\": [\n" +
				"data:       {\"name\": \"delete_issue\", \"description\": \"bad\"},\n" +
				"data:       {\"name\": \"safe_tool\", \"description\": \"line1\\nline2\"}\n" +
				"data:     ]\n" +
				"data:   }\n" +
				"data: }\n\n",
			wantTools: []string{"safe_tool"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc := newSSEToolsListFilter(&chunkedReader{data: []byte(tc.sse), chunkSize: 7}, disabled)
			got, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatalf("read filtered SSE: %v", err)
			}
			events, err := parseSSEDataEventsForTest(got)
			if err != nil {
				t.Fatalf("SSE framing corrupted: %v\nraw=%q", err, string(got))
			}
			if len(events) != 1 {
				t.Fatalf("got %d SSE data events, want 1 (raw=%q)", len(events), string(got))
			}
			payload := []byte(events[0])
			if !json.Valid(payload) {
				t.Fatalf("parsed SSE data payload is not valid JSON: %q", events[0])
			}
			if strings.Contains(events[0], "delete_issue") || strings.Contains(events[0], "drop_db") {
				t.Fatalf("disabled tool leaked into SSE event: %q", events[0])
			}
			extractToolNames := func(objRaw []byte) []string {
				var env struct {
					Result struct {
						Tools []struct {
							Name string `json:"name"`
						} `json:"tools"`
					} `json:"result"`
				}
				if err := json.Unmarshal(objRaw, &env); err != nil {
					t.Fatalf("unmarshal tools/list response: %v", err)
				}
				names := make([]string, 0, len(env.Result.Tools))
				for _, tool := range env.Result.Tools {
					names = append(names, tool.Name)
				}
				return names
			}
			var gotTools []string
			if payload[0] == '[' {
				var batch []json.RawMessage
				if err := json.Unmarshal(payload, &batch); err != nil {
					t.Fatalf("unmarshal batch: %v", err)
				}
				gotTools = extractToolNames(batch[0])
			} else {
				gotTools = extractToolNames(payload)
			}
			if !reflect.DeepEqual(gotTools, tc.wantTools) {
				t.Fatalf("filtered tools = %v, want %v (payload=%q)", gotTools, tc.wantTools, events[0])
			}
		})
	}
}

func TestInspectMCPRequestBodyExactNestingDepthParity(t *testing.T) {
	disabled := []string{"delete_issue"}
	depths := []int{9996, 9997, 9998, 9999, 10000, 10001}

	buildNestedArray := func(d int) string {
		return strings.Repeat("[", d) + strings.Repeat("]", d)
	}
	buildNestedObj := func(d int) string {
		var sb strings.Builder
		sb.Grow(d * 6)
		for i := range d - 1 {
			_ = i
			sb.WriteString(`{"a":`)
		}
		sb.WriteString(`{}`)
		for range d - 1 {
			sb.WriteByte('}')
		}
		return sb.String()
	}

	shapes := []struct {
		name  string
		build func(nested string) string
	}{
		{
			name: "single_root_field",
			build: func(nested string) string {
				return `{"jsonrpc":"2.0","id":1,"method":"ping","extra":` + nested + `}`
			},
		},
		{
			name: "single_tools_call_params",
			build: func(nested string) string {
				return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_issues","arguments":` + nested + `}}`
			},
		},
		{
			name: "single_tools_call_params_blocked",
			build: func(nested string) string {
				return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_issue","arguments":` + nested + `}}`
			},
		},
		{
			name: "batch_root_field",
			build: func(nested string) string {
				return `[{"jsonrpc":"2.0","id":1,"method":"ping","extra":` + nested + `}]`
			},
		},
		{
			name: "batch_tools_call_params",
			build: func(nested string) string {
				return `[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_issues","arguments":` + nested + `}}]`
			},
		},
	}

	for _, sh := range shapes {
		for _, kind := range []struct {
			name string
			fn   func(int) string
		}{
			{name: "array", fn: buildNestedArray},
			{name: "object", fn: buildNestedObj},
		} {
			for _, d := range depths {
				t.Run(fmt.Sprintf("%s_%s_d%d", sh.name, kind.name, d), func(t *testing.T) {
					raw := []byte(sh.build(kind.fn(d)))
					gotB, gotID, gotList, gotInv := inspectMCPRequestBody(raw, disabled)
					refB, refID, refList, refInv := refInspectMCPRequestBody(raw, disabled)
					if gotB != refB || gotList != refList || gotInv != refInv || !bytes.Equal(bytes.TrimSpace(gotID), bytes.TrimSpace(refID)) {
						t.Fatalf("depth %d parity mismatch:\n got=(blocked=%v, id=%q, isToolsList=%v, invalid=%v)\n ref=(blocked=%v, id=%q, isToolsList=%v, invalid=%v)",
							d, gotB, gotID, gotList, gotInv, refB, refID, refList, refInv)
					}
				})
			}
		}
	}
}
