package store

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// queryScopes 是不按租户过滤的查询必须声明的作用域（"-- scope: <作用域> <原因>"）：
// platform 平台作用域的后台任务与超级管理员操作；user 按用户读写自己跨租户的数据；credential 以凭据摘要定位、尚不知道租户；
// identity 以节点或实例证书中的 ID 定位；public 公开读取。
var queryScopes = []string{"platform", "user", "credential", "identity", "public"}

var (
	sqlSubqueryStartRE   = regexp.MustCompile(`(?is)^\(\s*(SELECT|WITH|INSERT|UPDATE|DELETE)\b`)
	sqlTokenRE           = regexp.MustCompile(`[(),;]|\b[A-Za-z_][A-Za-z0-9_]*\b|[^(),;\sA-Za-z_]+|\s+`)
	sqlWordRE            = regexp.MustCompile(`^[A-Za-z_]`)
	sqlStringLiteralRE   = regexp.MustCompile(`'(?:''|[^'])*'`)
	sqlAnySubqRE         = regexp.MustCompile(`(?i)\(__subq_(\d+)__\)`)
	sqlStopAliasKeywords = []string{
		"WHERE", "JOIN", "LEFT", "RIGHT", "INNER", "FULL", "CROSS", "ON", "SET", "VALUES", "USING",
		"GROUP", "ORDER", "LIMIT", "OFFSET", "RETURNING", "HAVING", "UNION", "INTERSECT", "EXCEPT", "FOR", "WINDOW",
	}
	insertTenantColRE = regexp.MustCompile(`(?is)^\s*INSERT\s+INTO\s+\w+\s*\([^)]*\btenant_id\b[^)]*\)`)

	// sqlPureParamPat 只匹配单个参数占位符（含可选类型转换），绝不匹配 COALESCE / NULLIF / CASE 等可回退到列值的复合表达式。
	sqlPureParamPat = `(?:\$\d+|sqlc\.(?:n?arg)\s*\(\s*''\s*\)|@[a-z_][a-z0-9_]*)(?:\s*::\s*[a-z_][a-z0-9_]*(?:\s*\[\s*\])?)*`
	sqlTypeCastPat  = `(?:\s*::\s*[a-z_][a-z0-9_]*(?:\s*\[\s*\])?)*`
)

func extractSQLBlocks(sql string) []string {
	var blocks []string
	var walkBlock func(string) int
	var walkExpr func(string) string
	walkExpr = func(s string) string {
		var out strings.Builder
		for i := 0; i < len(s); {
			if s[i] == '(' {
				depth, j := 1, i+1
				for j < len(s) && depth > 0 {
					switch s[j] {
					case '(':
						depth++
					case ')':
						depth--
					}
					j++
				}
				inner := s[i:j]
				if sqlSubqueryStartRE.MatchString(inner) {
					idx := walkBlock(inner[1 : len(inner)-1])
					fmt.Fprintf(&out, "(__subq_%d__)", idx)
				} else {
					out.WriteByte('(')
					out.WriteString(walkExpr(inner[1 : len(inner)-1]))
					out.WriteByte(')')
				}
				i = j
				continue
			}
			out.WriteByte(s[i])
			i++
		}
		return out.String()
	}
	walkBlock = func(s string) int {
		b := walkExpr(s)
		idx := len(blocks)
		blocks = append(blocks, b)
		return idx
	}
	walkBlock(sql)
	return blocks
}

func splitSetOps(block string) []string {
	var (
		parts []string
		cur   strings.Builder
		depth int
	)
	for _, tok := range sqlTokenRE.FindAllString(block, -1) {
		switch {
		case tok == "(":
			depth++
			cur.WriteString(tok)
		case tok == ")":
			depth = max(0, depth-1)
			cur.WriteString(tok)
		case depth == 0 && slices.Contains([]string{"UNION", "INTERSECT", "EXCEPT"}, strings.ToUpper(tok)):
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteString(tok)
		}
	}
	return append(parts, cur.String())
}

// extractFilterClauses 只提取单个查询分支顶层的 INNER JOIN ... ON 与 WHERE 过滤条件；
// LEFT / RIGHT / FULL OUTER JOIN 的 ON 子句只过滤可选侧，不能限制基表扫描范围，因此不计入。
func extractFilterClauses(branch string) string {
	stopWhere := []string{"GROUP", "ORDER", "LIMIT", "OFFSET", "RETURNING", "HAVING", "WINDOW", "FOR", "ON"}
	stopOn := []string{"JOIN", "LEFT", "RIGHT", "INNER", "FULL", "CROSS", "WHERE", "GROUP", "ORDER", "LIMIT", "OFFSET", "RETURNING", "HAVING", "WINDOW", "FOR"}
	var (
		buf              strings.Builder
		depth            int
		mode             string
		prevWord         string
		inInnerJoin      bool
		outerJoinPending bool
	)
	for _, tok := range sqlTokenRE.FindAllString(branch, -1) {
		up := strings.ToUpper(tok)
		switch {
		case tok == "(":
			if mode != "" {
				buf.WriteString(tok)
			}
			depth++
		case tok == ")":
			depth = max(0, depth-1)
			if mode != "" {
				buf.WriteString(tok)
			}
		case depth == 0:
			switch {
			case slices.Contains([]string{"LEFT", "RIGHT", "FULL"}, up):
				outerJoinPending = true
				if mode == "ON" {
					mode = ""
				}
			case up == "JOIN":
				inInnerJoin = !outerJoinPending
				outerJoinPending = false
				if mode == "ON" {
					mode = ""
				}
			case up == "WHERE" && prevWord != "FILTER":
				mode = "WHERE"
				inInnerJoin = false
				outerJoinPending = false
				buf.WriteString(" AND ")
			case up == "ON" && inInnerJoin:
				mode = "ON"
				inInnerJoin = false
				buf.WriteString(" AND ")
			case up == "ON":
				inInnerJoin = false
			case tok == ";":
				mode = ""
			case mode == "WHERE" && slices.Contains(stopWhere, up):
				mode = ""
			case mode == "ON" && slices.Contains(stopOn, up):
				mode = ""
			case mode != "":
				buf.WriteString(tok)
			}
			if sqlWordRE.MatchString(tok) {
				if !slices.Contains([]string{"LEFT", "RIGHT", "FULL", "OUTER", "NATURAL", "JOIN"}, up) {
					outerJoinPending = false
				}
				prevWord = up
			}
		default:
			if mode != "" {
				buf.WriteString(tok)
			}
		}
	}
	return buf.String()
}

type branchTableRef struct {
	table           string
	alias           string
	isTenant        bool
	isTenants       bool
	subqIdx         int
	cteExplicitCols bool
	optional        bool
	optionalOn      string
	priorPeers      map[string]bool
	unparseable     bool
	duplicateRef    bool
}

func extractFromTail(branch string) string {
	stopTail := []string{"WHERE", "GROUP", "ORDER", "LIMIT", "OFFSET", "RETURNING", "HAVING", "WINDOW", "FOR", ";"}
	tokens := sqlTokenRE.FindAllString(branch, -1)

	firstWord := ""
	for _, tok := range tokens {
		if sqlWordRE.MatchString(tok) {
			firstWord = strings.ToUpper(tok)
			break
		}
	}

	if firstWord == "DELETE" {
		var (
			fromBuf  strings.Builder
			usingBuf strings.Builder
			depth    int
			section  string
		)
		writeSection := func(s string) {
			switch section {
			case "FROM":
				fromBuf.WriteString(s)
			case "USING":
				usingBuf.WriteString(s)
			}
		}
		for _, tok := range tokens {
			up := strings.ToUpper(tok)
			switch {
			case tok == "(":
				depth++
				writeSection(tok)
			case tok == ")":
				depth = max(0, depth-1)
				writeSection(tok)
			case depth == 0 && section == "" && up == "FROM":
				section = "FROM"
			case depth == 0 && section == "FROM" && up == "USING":
				section = "USING"
			case depth == 0 && (section == "FROM" || section == "USING") && slices.Contains(stopTail, up):
				section = "DONE"
			default:
				writeSection(tok)
			}
			if section == "DONE" {
				break
			}
		}
		if strings.TrimSpace(usingBuf.String()) != "" {
			return strings.TrimSpace(fromBuf.String()) + " , " + strings.TrimSpace(usingBuf.String())
		}
		return fromBuf.String()
	}

	var (
		buf      strings.Builder
		depth    int
		inFrom   bool
		prevWord string
	)
	for _, tok := range tokens {
		up := strings.ToUpper(tok)
		switch {
		case tok == "(":
			if inFrom {
				buf.WriteString(tok)
			}
			depth++
		case tok == ")":
			depth = max(0, depth-1)
			if inFrom {
				buf.WriteString(tok)
			}
		case depth == 0:
			if !inFrom && up == "FROM" && prevWord != "DISTINCT" {
				inFrom = true
			} else if inFrom && slices.Contains(stopTail, up) {
				return buf.String()
			} else if inFrom {
				buf.WriteString(tok)
			}
			if sqlWordRE.MatchString(tok) {
				prevWord = up
			}
		default:
			if inFrom {
				buf.WriteString(tok)
			}
		}
	}
	return buf.String()
}

type rawJoinItem struct {
	op   string
	head string
	on   string
}

func splitJoinItems(tail string) []rawJoinItem {
	tokens := sqlTokenRE.FindAllString(tail, -1)
	joinMods := []string{"LEFT", "RIGHT", "FULL", "INNER", "CROSS", "OUTER", "NATURAL"}
	var (
		items   []rawJoinItem
		curOp   = "FIRST"
		headBuf strings.Builder
		onBuf   strings.Builder
		inOn    bool
		depth   int
		modBuf  []string
	)
	flushMod := func() {
		for _, m := range modBuf {
			if inOn {
				onBuf.WriteString(m)
			} else {
				headBuf.WriteString(m)
			}
		}
		modBuf = nil
	}
	emit := func(nextOp string) {
		items = append(items, rawJoinItem{
			op:   curOp,
			head: headBuf.String(),
			on:   onBuf.String(),
		})
		curOp = nextOp
		headBuf.Reset()
		onBuf.Reset()
		inOn = false
	}
	for _, tok := range tokens {
		up := strings.ToUpper(tok)
		if tok == "(" {
			flushMod()
			depth++
			if inOn {
				onBuf.WriteString(tok)
			} else {
				headBuf.WriteString(tok)
			}
			continue
		}
		if tok == ")" {
			flushMod()
			depth = max(0, depth-1)
			if inOn {
				onBuf.WriteString(tok)
			} else {
				headBuf.WriteString(tok)
			}
			continue
		}
		if depth > 0 {
			if inOn {
				onBuf.WriteString(tok)
			} else {
				headBuf.WriteString(tok)
			}
			continue
		}
		if slices.Contains(joinMods, up) {
			modBuf = append(modBuf, tok)
			continue
		}
		if len(modBuf) > 0 && strings.TrimSpace(tok) == "" {
			modBuf = append(modBuf, tok)
			continue
		}
		if up == "JOIN" {
			var words []string
			for _, m := range modBuf {
				if w := strings.TrimSpace(m); w != "" {
					words = append(words, strings.ToUpper(w))
				}
			}
			modBuf = nil
			words = append(words, "JOIN")
			emit(strings.Join(words, " "))
			continue
		}
		flushMod()
		if tok == "," {
			emit(",")
			continue
		}
		if up == "ON" && !inOn {
			inOn = true
			continue
		}
		if inOn {
			onBuf.WriteString(tok)
		} else {
			headBuf.WriteString(tok)
		}
	}
	flushMod()
	if strings.TrimSpace(headBuf.String()) != "" || len(items) > 0 {
		emit("")
	}
	return items
}

func parseTableSeg(seg string, tenantTables map[string]bool, cteSubqs map[string]int, cteExplicitCols map[string]bool) (branchTableRef, bool) {
	s := strings.TrimSpace(seg)
	if m := regexp.MustCompile(`(?i)^(?:LATERAL\s+)?\(__subq_(\d+)__\)(?:\s+(?:AS\s+)?([A-Za-z_]\w*))?(.*)$`).FindStringSubmatch(s); m != nil {
		if strings.HasPrefix(strings.TrimSpace(m[3]), "(") {
			// 派生表列重命名（如 FROM (SELECT name ...) AS c(tenant_id)）可伪造列名，直接拒绝。
			return branchTableRef{}, false
		}
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			return branchTableRef{}, false
		}
		alias := fmt.Sprintf("__subq_%d__", idx)
		if m[2] != "" && !slices.Contains(sqlStopAliasKeywords, strings.ToUpper(m[2])) {
			alias = strings.ToLower(m[2])
		}
		return branchTableRef{alias: alias, subqIdx: idx}, true
	}
	m := regexp.MustCompile(`(?i)^(?:LATERAL\s+|ONLY\s+)?([A-Za-z_]\w*)(?:\s*\([^)]*\))?(?:\s+(?:AS\s+)?([A-Za-z_]\w*))?(.*)$`).FindStringSubmatch(s)
	if m == nil {
		return branchTableRef{}, false
	}
	if strings.HasPrefix(strings.TrimSpace(m[3]), "(") {
		return branchTableRef{}, false
	}
	tbl := strings.ToLower(m[1])
	if slices.Contains(sqlStopAliasKeywords, strings.ToUpper(tbl)) {
		return branchTableRef{}, false
	}
	alias := tbl
	if m[2] != "" && !slices.Contains(sqlStopAliasKeywords, strings.ToUpper(m[2])) {
		alias = strings.ToLower(m[2])
	}
	if cteIdx, ok := cteSubqs[tbl]; ok {
		return branchTableRef{
			table:           tbl,
			alias:           alias,
			subqIdx:         cteIdx,
			cteExplicitCols: cteExplicitCols[tbl],
		}, true
	}
	return branchTableRef{
		table:     tbl,
		alias:     alias,
		isTenant:  tenantTables[tbl],
		isTenants: tbl == "tenants",
		subqIdx:   -1,
	}, true
}

func parseBranchTables(branch string, tenantTables map[string]bool, cteSubqs map[string]int, cteExplicitCols map[string]bool) []branchTableRef {
	var refs []branchTableRef
	seen := map[string]bool{}
	if up := regexp.MustCompile(`(?i)^\s*(?:WITH\b.*?\)\s*)?UPDATE\s+(?:ONLY\s+)?([A-Za-z_]\w*)(?:\s+(?:AS\s+)?([A-Za-z_]\w*))?`).FindStringSubmatch(branch); up != nil {
		tbl := strings.ToLower(up[1])
		alias := tbl
		if up[2] != "" && !slices.Contains(sqlStopAliasKeywords, strings.ToUpper(up[2])) {
			alias = strings.ToLower(up[2])
		}
		refs = append(refs, branchTableRef{
			table: tbl, alias: alias, isTenant: tenantTables[tbl], isTenants: tbl == "tenants", subqIdx: -1,
		})
		seen[alias] = true
	}
	tail := extractFromTail(branch)
	if strings.TrimSpace(tail) == "" {
		return refs
	}
	for _, item := range splitJoinItems(tail) {
		trimmedHead := strings.TrimSpace(item.head)
		if trimmedHead == "" {
			continue
		}
		ref, ok := parseTableSeg(trimmedHead, tenantTables, cteSubqs, cteExplicitCols)
		if !ok {
			// 括号连接组（如 LEFT JOIN (a JOIN b ON ...)）无法安全消解别名，直接记为不可解析并拒绝。
			refs = append(refs, branchTableRef{unparseable: true})
			continue
		}
		if seen[ref.alias] {
			ref.duplicateRef = true
		}
		switch {
		case strings.Contains(item.op, "LEFT"):
			peers := map[string]bool{}
			for k := range seen {
				peers[k] = true
			}
			ref.optional = true
			ref.optionalOn = item.on
			ref.priorPeers = peers
		case strings.Contains(item.op, "RIGHT"):
			for i := range refs {
				refs[i].optional = true
				refs[i].optionalOn = item.on
				refs[i].priorPeers = map[string]bool{ref.alias: true}
			}
		case strings.Contains(item.op, "FULL"):
			// FULL OUTER JOIN 的 ON 子句不会过滤任一侧基表，两侧都必须由顶层 WHERE 单独约束。
			for i := range refs {
				refs[i].optional = true
				refs[i].optionalOn = ""
				refs[i].priorPeers = nil
			}
			ref.optional = true
			ref.optionalOn = ""
			ref.priorPeers = nil
		}
		refs = append(refs, ref)
		seen[ref.alias] = true
	}
	return refs
}

func extractWhereClause(branch string) string {
	stopWhere := []string{"GROUP", "ORDER", "LIMIT", "OFFSET", "RETURNING", "HAVING", "WINDOW", "FOR", "ON"}
	var (
		buf      strings.Builder
		depth    int
		inWhere  bool
		prevWord string
	)
	for _, tok := range sqlTokenRE.FindAllString(branch, -1) {
		up := strings.ToUpper(tok)
		switch {
		case tok == "(":
			if inWhere {
				buf.WriteString(tok)
			}
			depth++
		case tok == ")":
			depth = max(0, depth-1)
			if inWhere {
				buf.WriteString(tok)
			}
		case depth == 0:
			switch {
			case tok == ";":
				inWhere = false
			case up == "WHERE" && prevWord != "FILTER":
				inWhere = true
				buf.WriteByte(' ')
			case inWhere && slices.Contains(stopWhere, up):
				inWhere = false
			case inWhere:
				buf.WriteString(tok)
			}
			if sqlWordRE.MatchString(tok) {
				prevWord = up
			}
		default:
			if inWhere {
				buf.WriteString(tok)
			}
		}
	}
	return buf.String()
}

func trimOuterParens(s string) string {
	for {
		s = strings.TrimSpace(s)
		if len(s) < 2 || s[0] != '(' || s[len(s)-1] != ')' {
			return s
		}
		depth := 0
		wrapped := true
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 && i < len(s)-1 {
					wrapped = false
				}
			}
		}
		if !wrapped {
			return s
		}
		s = s[1 : len(s)-1]
	}
}

func splitTopLevelKeyword(s, kw string) []string {
	var (
		parts []string
		cur   strings.Builder
		depth int
	)
	for _, tok := range sqlTokenRE.FindAllString(s, -1) {
		switch {
		case tok == "(":
			depth++
			cur.WriteString(tok)
		case tok == ")":
			depth = max(0, depth-1)
			cur.WriteString(tok)
		case depth == 0 && strings.EqualFold(tok, kw):
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteString(tok)
		}
	}
	parts = append(parts, cur.String())
	return parts
}

var (
	sqlLeadingNotRE         = regexp.MustCompile(`(?is)^\s*NOT\b`)
	sqlTrailingNegatedValRE = regexp.MustCompile(`(?is)\bIS\s+(?:FALSE|UNKNOWN|NOT\s+TRUE)\b|=\s*false\b|!=\s*true\b|<>\s*true\b`)
)

// predicateHolds 按 SQL 布尔运算符优先级（OR 最低、AND 次之、NOT 最高）判定表达式是否必然满足 matchAtom。
func predicateHolds(preds string, matchAtom func(string) bool) bool {
	var checkExpr func(string) bool
	checkExpr = func(expr string) bool {
		expr = trimOuterParens(expr)
		if expr == "" {
			return false
		}
		arms := splitTopLevelKeyword(expr, "OR")
		if len(arms) > 1 {
			for _, a := range arms {
				if !checkExpr(a) {
					return false
				}
			}
			return true
		}
		conjuncts := splitTopLevelKeyword(expr, "AND")
		if len(conjuncts) > 1 {
			for _, c := range conjuncts {
				if checkExpr(c) {
					return true
				}
			}
			return false
		}
		if sqlLeadingNotRE.MatchString(expr) || sqlTrailingNegatedValRE.MatchString(expr) {
			return false
		}
		return matchAtom(expr)
	}
	return checkExpr(preds)
}

func atomDirectlySeedsTenantAlias(
	atom, alias, table string, allowUnqualified bool,
	localAll, ancTenants, ancTenantsID map[string]bool,
) bool {
	a := trimOuterParens(atom)
	qualPat := regexp.QuoteMeta(alias) + `\.`
	if allowUnqualified {
		qualPat = `(?:` + regexp.QuoteMeta(alias) + `\.)?`
	}
	colPat := qualPat + `tenant_id` + sqlTypeCastPat

	// 1. 直接与纯参数或内置租户函数比较（整条原子比较两端锚定，拒绝 COALESCE / NULLIF / CASE 等复合表达式）。
	directEq := regexp.MustCompile(`(?is)^` + colPat + `\s*=\s*` + sqlPureParamPat + `$|^` + sqlPureParamPat + `\s*=\s*` + colPat + `$`)
	directAny := regexp.MustCompile(`(?is)^` + colPat + `\s*=\s*ANY\s*\(\s*` + sqlPureParamPat + `\s*\)$`)
	directIn := regexp.MustCompile(`(?is)^` + colPat + `\s+IN\s*\(\s*` + sqlPureParamPat + `(?:\s*,\s*` + sqlPureParamPat + `)*\s*\)$`)
	directFn := regexp.MustCompile(`(?is)^` + colPat + `\s*=\s*app_(?:tenant_id|pool_tenant)\s*\(\s*\)$|^app_(?:tenant_id|pool_tenant)\s*\(\s*\)\s*=\s*` + colPat + `$`)
	if directEq.MatchString(a) || directAny.MatchString(a) || directIn.MatchString(a) || directFn.MatchString(a) {
		return true
	}

	// 2. 与外层已受租户约束的祖先别名做等值关联。
	for anc := range ancTenants {
		if localAll[anc] {
			continue
		}
		ancCol := regexp.QuoteMeta(anc) + `\.tenant_id` + sqlTypeCastPat
		corr := regexp.MustCompile(`(?is)^` + colPat + `\s*=\s*` + ancCol + `$|^` + ancCol + `\s*=\s*` + colPat + `$`)
		if corr.MatchString(a) {
			return true
		}
	}
	for anc := range ancTenantsID {
		if localAll[anc] {
			continue
		}
		ancID := regexp.QuoteMeta(anc) + `\.id` + sqlTypeCastPat
		corrID := regexp.MustCompile(`(?is)^` + colPat + `\s*=\s*` + ancID + `$|^` + ancID + `\s*=\s*` + colPat + `$`)
		if corrID.MatchString(a) {
			return true
		}
		if table == "target_pool_grants" {
			planCol := qualPat + `plan_id` + sqlTypeCastPat
			ancPlan := regexp.QuoteMeta(anc) + `\.plan_id` + sqlTypeCastPat
			corrPlan := regexp.MustCompile(`(?is)^` + planCol + `\s*=\s*` + ancPlan + `$|^` + ancPlan + `\s*=\s*` + planCol + `$`)
			if corrPlan.MatchString(a) {
				return true
			}
		}
	}
	return false
}

func refExposesScopedTenantID(r branchTableRef, blockProjectsTenantID []bool, selfSubqIdx int) bool {
	if r.isTenant {
		return true
	}
	return r.subqIdx >= 0 && !r.cteExplicitCols && r.subqIdx != selfSubqIdx && r.subqIdx < len(blockProjectsTenantID) && blockProjectsTenantID[r.subqIdx]
}

func extractSelectProjectionItems(branch string) ([]string, bool) {
	stopSelect := []string{"FROM", "WHERE", "GROUP", "ORDER", "LIMIT", "OFFSET", "HAVING", "WINDOW", "FOR", ";"}
	tokens := sqlTokenRE.FindAllString(branch, -1)
	var (
		items       []string
		cur         strings.Builder
		depth       int
		inSelect    bool
		skipDistOn  bool
		prevSelectW string
	)
	for _, tok := range tokens {
		up := strings.ToUpper(tok)
		switch {
		case tok == "(":
			depth++
			if inSelect && !skipDistOn {
				cur.WriteString(tok)
			}
		case tok == ")":
			depth = max(0, depth-1)
			if skipDistOn && depth == 0 {
				skipDistOn = false
				continue
			}
			if inSelect && !skipDistOn {
				cur.WriteString(tok)
			}
		case depth == 0:
			if !inSelect {
				if up == "SELECT" {
					inSelect = true
					prevSelectW = "SELECT"
				}
				continue
			}
			if prevSelectW == "SELECT" && (up == "DISTINCT" || up == "ALL") {
				prevSelectW = up
				continue
			}
			if prevSelectW == "DISTINCT" && up == "ON" {
				skipDistOn = true
				prevSelectW = ""
				continue
			}
			if slices.Contains(stopSelect, up) {
				items = append(items, cur.String())
				return items, true
			}
			if tok == "," {
				items = append(items, cur.String())
				cur.Reset()
				continue
			}
			if sqlWordRE.MatchString(tok) {
				prevSelectW = ""
			}
			cur.WriteString(tok)
		default:
			if inSelect && !skipDistOn {
				cur.WriteString(tok)
			}
		}
	}
	if inSelect {
		items = append(items, cur.String())
		return items, true
	}
	return nil, false
}

func splitProjectionAlias(item string) (expr, outName string) {
	type spanTok struct {
		tok   string
		upper string
		start int
	}
	var top []spanTok
	depth := 0
	pos := 0
	for _, tok := range sqlTokenRE.FindAllString(item, -1) {
		st := pos
		pos += len(tok)
		switch tok {
		case "(":
			depth++
		case ")":
			depth = max(0, depth-1)
			if depth == 0 {
				top = append(top, spanTok{tok: tok, upper: tok, start: st})
			}
		default:
			if depth == 0 && strings.TrimSpace(tok) != "" {
				top = append(top, spanTok{tok: tok, upper: strings.ToUpper(tok), start: st})
			}
		}
	}
	if len(top) >= 3 && top[len(top)-2].upper == "AS" && sqlWordRE.MatchString(top[len(top)-1].tok) {
		return strings.TrimSpace(item[:top[len(top)-2].start]), strings.ToLower(top[len(top)-1].tok)
	}
	nonAliasWords := []string{"NULL", "TRUE", "FALSE", "UNKNOWN", "END", "ASC", "DESC"}
	if len(top) >= 2 && sqlWordRE.MatchString(top[len(top)-1].tok) &&
		!slices.Contains(nonAliasWords, top[len(top)-1].upper) &&
		!slices.Contains(sqlStopAliasKeywords, top[len(top)-1].upper) {
		prev := top[len(top)-2].tok
		if prev == ")" || sqlWordRE.MatchString(prev) || strings.HasSuffix(prev, "'") || strings.HasPrefix(prev, "$") {
			return strings.TrimSpace(item[:top[len(top)-1].start]), strings.ToLower(top[len(top)-1].tok)
		}
	}
	stripped := regexp.MustCompile(`(?is)`+sqlTypeCastPat+`$`).ReplaceAllString(trimOuterParens(item), "")
	if m := regexp.MustCompile(`(?i)^(?:[A-Za-z_]\w*\s*\.\s*)?([A-Za-z_]\w*)$`).FindStringSubmatch(strings.TrimSpace(stripped)); m != nil {
		return strings.TrimSpace(item), strings.ToLower(m[1])
	}
	return strings.TrimSpace(item), ""
}

func branchProjectsScopedTenantID(
	branch string, allScoped bool, refs []branchTableRef,
	seeded map[string]bool, refsByAlias map[string]branchTableRef,
	blockProjectsTenantID []bool, maxSubqIdx int,
) bool {
	if !allScoped {
		return false
	}
	items, ok := extractSelectProjectionItems(branch)
	if !ok {
		return false
	}
	pureExprRE := regexp.MustCompile(`(?is)^(?:` + sqlPureParamPat + `|app_(?:tenant_id|pool_tenant)\s*\(\s*\))$`)
	qualTenantColRE := regexp.MustCompile(`(?is)^([A-Za-z_]\w*)\s*\.\s*tenant_id` + sqlTypeCastPat + `$`)
	qualIDColRE := regexp.MustCompile(`(?is)^([A-Za-z_]\w*)\s*\.\s*id` + sqlTypeCastPat + `$`)
	unqualTenantColRE := regexp.MustCompile(`(?is)^tenant_id` + sqlTypeCastPat + `$`)
	starAliasRE := regexp.MustCompile(`(?i)^([A-Za-z_]\w*)\s*\.\s*\*$`)

	sawValid := false
	for _, rawItem := range items {
		it := strings.TrimSpace(rawItem)
		if it == "" {
			continue
		}
		if it == "*" {
			for _, r := range refs {
				if r.isTenant && !seeded[r.alias] {
					return false
				}
				if r.subqIdx >= 0 && (!seeded[r.alias] || !refExposesScopedTenantID(r, blockProjectsTenantID, maxSubqIdx)) {
					return false
				}
				if !r.optional && seeded[r.alias] && refExposesScopedTenantID(r, blockProjectsTenantID, maxSubqIdx) {
					sawValid = true
				}
			}
			continue
		}
		if sm := starAliasRE.FindStringSubmatch(it); sm != nil {
			a := strings.ToLower(sm[1])
			r, exists := refsByAlias[a]
			if !exists {
				continue
			}
			if !r.optional && seeded[a] && refExposesScopedTenantID(r, blockProjectsTenantID, maxSubqIdx) {
				sawValid = true
			} else if r.isTenant || r.subqIdx >= 0 {
				return false
			}
			continue
		}
		expr, outName := splitProjectionAlias(it)
		if outName != "tenant_id" {
			continue
		}
		e := trimOuterParens(expr)
		if pureExprRE.MatchString(e) {
			sawValid = true
			continue
		}
		if qm := qualTenantColRE.FindStringSubmatch(e); qm != nil {
			a := strings.ToLower(qm[1])
			if r, exists := refsByAlias[a]; exists && !r.optional && seeded[a] && refExposesScopedTenantID(r, blockProjectsTenantID, maxSubqIdx) {
				sawValid = true
				continue
			}
			return false
		}
		if im := qualIDColRE.FindStringSubmatch(e); im != nil {
			a := strings.ToLower(im[1])
			if r, exists := refsByAlias[a]; exists && !r.optional && seeded[a] && r.isTenants {
				sawValid = true
				continue
			}
			return false
		}
		if unqualTenantColRE.MatchString(e) && len(refs) == 1 && !refs[0].optional && seeded[refs[0].alias] &&
			refExposesScopedTenantID(refs[0], blockProjectsTenantID, maxSubqIdx) {
			sawValid = true
			continue
		}
		return false
	}
	return sawValid
}

func atomConnectsToSeededPeer(
	atom string, ref branchTableRef, allowUnqualified bool,
	seeded map[string]bool, refsByAlias map[string]branchTableRef,
	blockProjectsTenantID []bool, maxSubqIdx int,
) bool {
	a := trimOuterParens(atom)
	qAlias := regexp.QuoteMeta(ref.alias)
	qualPat := qAlias + `\.`
	if allowUnqualified {
		qualPat = `(?:` + qAlias + `\.)?`
	}
	for peer := range seeded {
		if peer == ref.alias || !seeded[peer] {
			continue
		}
		qPeer := regexp.QuoteMeta(peer)
		peerRef, hasPeerRef := refsByAlias[peer]
		switch {
		case hasPeerRef && peerRef.isTenants:
			// 与已锁定的 tenants 行按 tenant_id = tn.id（或资源池授权表按 plan_id = tn.plan_id）等值连接。
			idEq := regexp.MustCompile(`(?is)^` + qualPat + `tenant_id` + sqlTypeCastPat + `\s*=\s*` + qPeer + `\.id` + sqlTypeCastPat + `$|^` + qPeer + `\.id` + sqlTypeCastPat + `\s*=\s*` + qualPat + `tenant_id` + sqlTypeCastPat + `$`)
			if idEq.MatchString(a) {
				return true
			}
			if ref.table == "target_pool_grants" {
				planEq := regexp.MustCompile(`(?is)^` + qualPat + `plan_id` + sqlTypeCastPat + `\s*=\s*` + qPeer + `\.plan_id` + sqlTypeCastPat + `$|^` + qPeer + `\.plan_id` + sqlTypeCastPat + `\s*=\s*` + qualPat + `plan_id` + sqlTypeCastPat + `$`)
				if planEq.MatchString(a) {
					return true
				}
			}
		case hasPeerRef && refExposesScopedTenantID(peerRef, blockProjectsTenantID, maxSubqIdx):
			// 与已受租户约束的同层租户表或真实导出受约束 tenant_id 列的派生子查询/CTE 按 tenant_id 等值连接。
			tEq := regexp.MustCompile(`(?is)^` + qualPat + `tenant_id` + sqlTypeCastPat + `\s*=\s*` + qPeer + `\.tenant_id` + sqlTypeCastPat + `$|^` + qPeer + `\.tenant_id` + sqlTypeCastPat + `\s*=\s*` + qualPat + `tenant_id` + sqlTypeCastPat + `$`)
			if tEq.MatchString(a) {
				return true
			}
		}
	}
	return false
}

// evaluateBranchTenantScope 检验单个查询分支：分支中出现的每一个租户表引用（无论是保留侧还是外连接可选侧）都必须能从
// 纯参数绑定、内置租户函数、已受约束的外层祖先别名或真实导出受约束 tenant_id 列的派生子查询通过确定性等值边推导得到。
func evaluateBranchTenantScope(
	branch string, tenantTables map[string]bool, cteSubqs map[string]int, cteExplicitCols map[string]bool,
	blockFiltered, blockProjectsTenantID []bool, maxSubqIdx int,
	ancTenants, ancTenantsID map[string]bool,
) (usesTenant, allScoped, projectsTenantID bool, scopedTenantAliases, scopedTenantsIDAliases, declaredAliases map[string]bool) {
	scopedTenantAliases = map[string]bool{}
	scopedTenantsIDAliases = map[string]bool{}
	declaredAliases = map[string]bool{}

	refs := parseBranchTables(branch, tenantTables, cteSubqs, cteExplicitCols)
	localAll := map[string]bool{}
	refsByAlias := map[string]branchTableRef{}
	tenantRefCount := 0
	for _, r := range refs {
		if r.unparseable || r.duplicateRef {
			return true, false, false, scopedTenantAliases, scopedTenantsIDAliases, declaredAliases
		}
		localAll[r.alias] = true
		declaredAliases[r.alias] = true
		refsByAlias[r.alias] = r
		if r.isTenant {
			tenantRefCount++
		}
	}
	allowUnqualified := len(refs) == 1
	preds := extractFilterClauses(branch)
	wherePreds := extractWhereClause(branch)

	seeded := map[string]bool{}
	for _, r := range refs {
		if r.optional {
			continue
		}
		if r.subqIdx >= 0 && r.subqIdx != maxSubqIdx && r.subqIdx < len(blockFiltered) && blockFiltered[r.subqIdx] {
			seeded[r.alias] = true
			continue
		}
		if r.isTenants {
			q := regexp.QuoteMeta(r.alias)
			tnSeed := regexp.MustCompile(`(?is)^` + q + `\.(?:id|slug)` + sqlTypeCastPat + `\s*=\s*` + sqlPureParamPat + `$|^` + sqlPureParamPat + `\s*=\s*` + q + `\.(?:id|slug)` + sqlTypeCastPat + `$`)
			if predicateHolds(preds, func(atom string) bool {
				a := trimOuterParens(atom)
				if tnSeed.MatchString(a) {
					return true
				}
				for anc := range ancTenants {
					if localAll[anc] {
						continue
					}
					ancCol := regexp.QuoteMeta(anc) + `\.tenant_id` + sqlTypeCastPat
					corr := regexp.MustCompile(`(?is)^` + q + `\.id` + sqlTypeCastPat + `\s*=\s*` + ancCol + `$|^` + ancCol + `\s*=\s*` + q + `\.id` + sqlTypeCastPat + `$`)
					if corr.MatchString(a) {
						return true
					}
				}
				for anc := range ancTenantsID {
					if localAll[anc] {
						continue
					}
					ancID := regexp.QuoteMeta(anc) + `\.id` + sqlTypeCastPat
					corr := regexp.MustCompile(`(?is)^` + q + `\.id` + sqlTypeCastPat + `\s*=\s*` + ancID + `$|^` + ancID + `\s*=\s*` + q + `\.id` + sqlTypeCastPat + `$`)
					if corr.MatchString(a) {
						return true
					}
				}
				return false
			}) {
				seeded[r.alias] = true
			}
			continue
		}
		if r.isTenant {
			if predicateHolds(preds, func(atom string) bool {
				return atomDirectlySeedsTenantAlias(atom, r.alias, r.table, allowUnqualified, localAll, ancTenants, ancTenantsID)
			}) {
				seeded[r.alias] = true
			}
		}
	}

	// 对非外连接保留表传播等值约束；CROSS JOIN / 逗号连接因为不在 extractFilterClauses 的 ON 中，必须显式出现在顶层 WHERE 中。
	for {
		changed := false
		for _, r := range refs {
			if r.optional || seeded[r.alias] {
				continue
			}
			if r.isTenants {
				q := regexp.QuoteMeta(r.alias)
				if predicateHolds(preds, func(atom string) bool {
					a := trimOuterParens(atom)
					for peer := range seeded {
						if peer == r.alias || !seeded[peer] {
							continue
						}
						peerRef, ok := refsByAlias[peer]
						if !ok {
							continue
						}
						qPeer := regexp.QuoteMeta(peer)
						switch {
						case peerRef.isTenants:
							eq := regexp.MustCompile(`(?is)^` + q + `\.id` + sqlTypeCastPat + `\s*=\s*` + qPeer + `\.id` + sqlTypeCastPat + `$|^` + qPeer + `\.id` + sqlTypeCastPat + `\s*=\s*` + q + `\.id` + sqlTypeCastPat + `$`)
							if eq.MatchString(a) {
								return true
							}
						case refExposesScopedTenantID(peerRef, blockProjectsTenantID, maxSubqIdx):
							eq := regexp.MustCompile(`(?is)^` + q + `\.id` + sqlTypeCastPat + `\s*=\s*` + qPeer + `\.tenant_id` + sqlTypeCastPat + `$|^` + qPeer + `\.tenant_id` + sqlTypeCastPat + `\s*=\s*` + q + `\.id` + sqlTypeCastPat + `$`)
							if eq.MatchString(a) {
								return true
							}
						}
					}
					return false
				}) {
					seeded[r.alias] = true
					changed = true
				}
				continue
			}
			if !r.isTenant {
				continue
			}
			if predicateHolds(preds, func(atom string) bool {
				return atomDirectlySeedsTenantAlias(atom, r.alias, r.table, allowUnqualified, localAll, ancTenants, ancTenantsID) ||
					atomConnectsToSeededPeer(atom, r, allowUnqualified, seeded, refsByAlias, blockProjectsTenantID, maxSubqIdx)
			}) {
				seeded[r.alias] = true
				changed = true
			}
		}
		if !changed {
			break
		}
	}

	// 外连接可选侧租户表只能由其自身 ON 子句或顶层 WHERE 子句中的 tenant_id 等式约束（不允许仅按普通列连接而漏掉 tenant_id）。
	for _, r := range refs {
		if !r.optional || !r.isTenant {
			continue
		}
		allowedPeers := map[string]bool{}
		for p := range r.priorPeers {
			if seeded[p] {
				allowedPeers[p] = true
			}
		}
		checkOpt := func(expr string) bool {
			return predicateHolds(expr, func(atom string) bool {
				return atomDirectlySeedsTenantAlias(atom, r.alias, r.table, false, localAll, ancTenants, ancTenantsID) ||
					atomConnectsToSeededPeer(atom, r, false, allowedPeers, refsByAlias, blockProjectsTenantID, maxSubqIdx)
			})
		}
		if checkOpt(r.optionalOn) || checkOpt(wherePreds) {
			seeded[r.alias] = true
		}
	}

	for _, r := range refs {
		if r.optional || !seeded[r.alias] {
			continue
		}
		if r.isTenants {
			scopedTenantsIDAliases[r.alias] = true
		} else if refExposesScopedTenantID(r, blockProjectsTenantID, maxSubqIdx) {
			scopedTenantAliases[r.alias] = true
		}
	}

	if tenantRefCount == 0 {
		// 本分支没有直接扫描租户表（如 SELECT * FROM (__subq_0__) sub，或外层仅锁定 tenants 行供相关子查询引用）：
		for _, r := range refs {
			if !r.optional && ((r.subqIdx >= 0 && r.subqIdx != maxSubqIdx && r.subqIdx < len(blockFiltered) && blockFiltered[r.subqIdx]) || (r.isTenants && seeded[r.alias])) {
				proj := branchProjectsScopedTenantID(branch, true, refs, seeded, refsByAlias, blockProjectsTenantID, maxSubqIdx)
				return false, true, proj, scopedTenantAliases, scopedTenantsIDAliases, declaredAliases
			}
		}
		return false, false, false, scopedTenantAliases, scopedTenantsIDAliases, declaredAliases
	}

	allOK := true
	for _, r := range refs {
		if !r.isTenant {
			continue
		}
		if !seeded[r.alias] {
			allOK = false
		}
	}
	proj := branchProjectsScopedTenantID(branch, allOK, refs, seeded, refsByAlias, blockProjectsTenantID, maxSubqIdx)
	return true, allOK, proj, scopedTenantAliases, scopedTenantsIDAliases, declaredAliases
}

// TestTenantQueriesFilterByTenant 检查 AGENTS.md §3.5：涉及租户表的 sqlc 查询，过滤子句中带 tenant_id，或者以
// "-- scope:" 注释写明为什么不按租户过滤。RLS 仍是兜底；这里让每个例外都经过审查并留下原因。
func TestTenantQueriesFilterByTenant(t *testing.T) {
	tenantTables := map[string]bool{}
	createRE := regexp.MustCompile(`(?s)CREATE TABLE (?:IF NOT EXISTS )?(\w+)\s*\((.*?)\n\);`)
	alterRE := regexp.MustCompile(`ALTER TABLE (?:IF EXISTS )?(\w+)\s+ADD COLUMN (?:IF NOT EXISTS )?tenant_id\b`)
	columnRE := regexp.MustCompile(`(?m)^\s*tenant_id\b`)
	migrations, err := filepath.Glob("migrations/*.sql")
	if err != nil || len(migrations) == 0 {
		t.Fatalf("no migrations: %v", err)
	}
	for _, name := range migrations {
		raw, err := os.ReadFile(name) //nolint:gosec // 测试读取仓库内的迁移文件
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(raw), "-- +goose Down")
		for _, m := range createRE.FindAllStringSubmatch(up, -1) {
			if columnRE.MatchString(m[2]) {
				tenantTables[m[1]] = true
			}
		}
		for _, m := range alterRE.FindAllStringSubmatch(up, -1) {
			tenantTables[m[1]] = true
		}
	}
	// 有意不启用 RLS 的平台级表（见 rls_coverage_integration_test.go 的 platformTables）。
	delete(tenantTables, "signup_requests")
	delete(tenantTables, "runtime_verifications")
	if len(tenantTables) < 50 {
		t.Fatalf("found only %d tenant tables; the migration parser is broken", len(tenantTables))
	}

	usedTablesInBlock := func(b string, cteSubqs map[string]int, cteExplicitCols map[string]bool) ([]string, bool) {
		seenTbl := map[string]bool{}
		reads := false
		for _, br := range splitSetOps(b) {
			for _, r := range parseBranchTables(br, tenantTables, cteSubqs, cteExplicitCols) {
				if r.isTenant {
					seenTbl[r.table] = true
				}
			}
			tail := extractFromTail(br)
			for table := range tenantTables {
				if regexp.MustCompile(`(?i)\b` + table + `\b`).MatchString(tail) {
					seenTbl[table] = true
					reads = true
				}
				if regexp.MustCompile(`(?i)\bINTO\s+(?:ONLY\s+)?` + table + `\b`).MatchString(br) {
					seenTbl[table] = true
				}
			}
		}
		used := make([]string, 0, len(seenTbl))
		for tName := range seenTbl {
			used = append(used, tName)
		}
		return used, reads
	}

	files, err := filepath.Glob("queries/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	nameRE := regexp.MustCompile(`^-- name: (\w+)`)
	scopeRE := regexp.MustCompile(`(?m)^-- scope: (\w+) \S`)
	commentRE := regexp.MustCompile(`--[^\n]*`)
	cteDefRE := regexp.MustCompile(`(?i)\b([A-Za-z_]\w*)(\s*\([^)]*\))?\s+AS\s+(?:(?:NOT\s+)?MATERIALIZED\s+)?\(__subq_(\d+)__\)`)

	checkQuery := func(file, q string) (string, []string, string) {
		name := nameRE.FindStringSubmatch(q)[1]
		body := sqlStringLiteralRE.ReplaceAllString(commentRE.ReplaceAllString(q, ""), "''")
		blocks := extractSQLBlocks(body)
		type cteDecl struct {
			name         string
			subqIdx      int
			explicitCols bool
		}
		parentOf := make([]int, len(blocks))
		for i := range parentOf {
			parentOf[i] = -1
		}
		isCTE := make([]bool, len(blocks))
		ownCTEs := make([][]cteDecl, len(blocks))
		for pIdx, b := range blocks {
			for _, m := range sqlAnySubqRE.FindAllStringSubmatch(b, -1) {
				if k, convErr := strconv.Atoi(m[1]); convErr == nil && k < pIdx {
					parentOf[k] = pIdx
				}
			}
			for _, m := range cteDefRE.FindAllStringSubmatch(b, -1) {
				if k, convErr := strconv.Atoi(m[3]); convErr == nil && k < pIdx {
					isCTE[k] = true
					ownCTEs[pIdx] = append(ownCTEs[pIdx], cteDecl{
						name:         strings.ToLower(m[1]),
						subqIdx:      k,
						explicitCols: strings.TrimSpace(m[2]) != "",
					})
				}
			}
		}
		// 按 SQL 词法作用域自顶向下传播可见 CTE：同级后续 CTE 可见前置兄弟 CTE，内层子查询继承外层可见 CTE，内层同名 CTE 覆盖外层。
		cteSubqsByBlock := make([]map[string]int, len(blocks))
		cteExplicitColsByBlock := make([]map[string]bool, len(blocks))
		for pIdx := len(blocks) - 1; pIdx >= 0; pIdx-- {
			curMap := map[string]int{}
			curCols := map[string]bool{}
			if isCTE[pIdx] {
				for k, v := range cteSubqsByBlock[pIdx] {
					curMap[k] = v
				}
				for k, v := range cteExplicitColsByBlock[pIdx] {
					curCols[k] = v
				}
			} else if parentOf[pIdx] >= 0 {
				for k, v := range cteSubqsByBlock[parentOf[pIdx]] {
					curMap[k] = v
				}
				for k, v := range cteExplicitColsByBlock[parentOf[pIdx]] {
					curCols[k] = v
				}
			}
			for _, c := range ownCTEs[pIdx] {
				cMap := make(map[string]int, len(curMap))
				for k, v := range curMap {
					cMap[k] = v
				}
				cCols := make(map[string]bool, len(curCols))
				for k, v := range curCols {
					cCols[k] = v
				}
				cteSubqsByBlock[c.subqIdx] = cMap
				cteExplicitColsByBlock[c.subqIdx] = cCols
				curMap[c.name] = c.subqIdx
				if c.explicitCols {
					curCols[c.name] = true
				} else {
					delete(curCols, c.name)
				}
			}
			cteSubqsByBlock[pIdx] = curMap
			cteExplicitColsByBlock[pIdx] = curCols
		}

		usedSet := map[string]bool{}
		readsTenantTable := false
		blockUsesTenant := make([]bool, len(blocks))
		for idx, b := range blocks {
			u, r := usedTablesInBlock(b, cteSubqsByBlock[idx], cteExplicitColsByBlock[idx])
			if len(u) > 0 {
				blockUsesTenant[idx] = true
				for _, tName := range u {
					usedSet[tName] = true
				}
			}
			if r {
				readsTenantTable = true
			}
		}
		if len(usedSet) == 0 {
			return name, nil, ""
		}
		used := make([]string, 0, len(usedSet))
		for tName := range usedSet {
			used = append(used, tName)
		}
		scope := scopeRE.FindStringSubmatch(q)
		hasAnyFrom := false
		for _, b := range blocks {
			for _, br := range splitSetOps(b) {
				if strings.TrimSpace(extractFromTail(br)) != "" {
					hasAnyFrom = true
				}
			}
		}
		isSingleTenantInsert := insertTenantColRE.MatchString(body) && !readsTenantTable && !hasAnyFrom

		evalBlock := func(
			idx int, b string, blockFiltered, blockProjectsTenantID []bool,
			ancTenants, ancTenantsID map[string]bool,
		) (bool, bool, map[string]bool, map[string]bool) {
			branches := splitSetOps(b)
			blockOK := true
			blockAny := false
			allBranchesProjectTenantID := len(branches) > 0
			declaredInBlock := map[string]bool{}
			ownTenants := map[string]bool{}
			ownTenantsID := map[string]bool{}
			for _, br := range branches {
				brUsed, brReads := usedTablesInBlock(br, cteSubqsByBlock[idx], cteExplicitColsByBlock[idx])
				if len(brUsed) > 0 && !brReads && strings.TrimSpace(extractFromTail(br)) == "" && insertTenantColRE.MatchString(br) {
					blockAny = true
					allBranchesProjectTenantID = false
					continue
				}
				usesTenant, allScoped, projTenantID, tAliases, tnAliases, declAliases := evaluateBranchTenantScope(
					br, tenantTables, cteSubqsByBlock[idx], cteExplicitColsByBlock[idx],
					blockFiltered, blockProjectsTenantID, idx, ancTenants, ancTenantsID,
				)
				for a := range declAliases {
					declaredInBlock[a] = true
				}
				if !projTenantID {
					allBranchesProjectTenantID = false
				}
				if allScoped {
					blockAny = true
					if len(branches) == 1 {
						for k := range tAliases {
							ownTenants[k] = true
						}
						for k := range tnAliases {
							ownTenantsID[k] = true
						}
					}
					continue
				}
				if usesTenant || len(brUsed) > 0 {
					blockOK = false
				}
			}
			// SQL 词法作用域：本层声明的任何同名表/子查询别名都会遮蔽外层祖先别名；只有未被本层遮蔽的祖先别名，
			// 或本层自身已验证受约束的别名，才能继续向更深的相关子查询传递。
			mergedTenants := map[string]bool{}
			mergedTenantsID := map[string]bool{}
			for k := range ancTenants {
				if !declaredInBlock[k] {
					mergedTenants[k] = true
				}
			}
			for k := range ancTenantsID {
				if !declaredInBlock[k] {
					mergedTenantsID[k] = true
				}
			}
			if blockOK && blockAny {
				for k := range ownTenants {
					mergedTenants[k] = true
				}
				for k := range ownTenantsID {
					mergedTenantsID[k] = true
				}
			}
			return blockOK && blockAny, blockOK && blockAny && allBranchesProjectTenantID, mergedTenants, mergedTenantsID
		}

		blockFiltered := make([]bool, len(blocks))
		blockProjectsTenantID := make([]bool, len(blocks))
		blockScopedTenants := make([]map[string]bool, len(blocks))
		blockScopedTenantsID := make([]map[string]bool, len(blocks))
		inAncTenants := make([]map[string]bool, len(blocks))
		inAncTenantsID := make([]map[string]bool, len(blocks))
		for idx, b := range blocks {
			ok, proj, tAliases, tnAliases := evalBlock(idx, b, blockFiltered, blockProjectsTenantID, nil, nil)
			blockFiltered[idx] = ok
			blockProjectsTenantID[idx] = proj
			blockScopedTenants[idx] = tAliases
			blockScopedTenantsID[idx] = tnAliases
		}

		// 自外向内按 SQL 词法作用域传播祖先别名（中间层重定义同名别名时自动遮蔽外层别名），再自内向外刷新派生子查询与链式 CTE 状态。
		for range max(2, len(blocks)) {
			for idx := len(blocks) - 1; idx >= 0; idx-- {
				if parentOf[idx] < 0 {
					continue
				}
				p := parentOf[idx]
				var ancT, ancTN map[string]bool
				if isCTE[idx] {
					ancT = inAncTenants[p]
					ancTN = inAncTenantsID[p]
				} else {
					ancT = blockScopedTenants[p]
					ancTN = blockScopedTenantsID[p]
				}
				inAncTenants[idx] = ancT
				inAncTenantsID[idx] = ancTN
				ok, proj, tAliases, tnAliases := evalBlock(
					idx, blocks[idx], blockFiltered, blockProjectsTenantID, ancT, ancTN,
				)
				blockFiltered[idx] = ok
				blockProjectsTenantID[idx] = proj
				blockScopedTenants[idx] = tAliases
				blockScopedTenantsID[idx] = tnAliases
			}
			for idx, b := range blocks {
				ok, proj, tAliases, tnAliases := evalBlock(idx, b, blockFiltered, blockProjectsTenantID, inAncTenants[idx], inAncTenantsID[idx])
				blockFiltered[idx] = ok
				blockProjectsTenantID[idx] = proj
				blockScopedTenants[idx] = tAliases
				blockScopedTenantsID[idx] = tnAliases
			}
		}

		allTenantBlocksOK := true
		anyTenantBlockFiltered := false
		for idx := range blocks {
			if !blockUsesTenant[idx] {
				continue
			}
			if !blockFiltered[idx] {
				allTenantBlocksOK = false
			} else {
				anyTenantBlockFiltered = true
			}
		}

		outerIdx := len(blocks) - 1
		outerOK := blockFiltered[outerIdx] || !blockUsesTenant[outerIdx] || isSingleTenantInsert
		hasTenantFilter := allTenantBlocksOK && outerOK && (anyTenantBlockFiltered || isSingleTenantInsert)
		switch {
		case scope != nil && hasTenantFilter:
			return name, used, file + " " + name + " filters by tenant_id; remove its -- scope: comment"
		case scope != nil:
			if !slices.Contains(queryScopes, scope[1]) {
				return name, used, file + " " + name + ": unknown scope " + scope[1]
			}
			return name, used, ""
		case hasTenantFilter:
			return name, used, ""
		default:
			slices.Sort(used)
			return name, used, file + " " + name + " reads or writes " + strings.Join(used, ",") +
				" without a tenant_id condition: add one, or declare why with \"-- scope: <" + strings.Join(queryScopes, "|") + "> <reason>\""
		}
	}

	checked := 0
	mustScope := map[string]bool{
		"ListEnvironmentConfirmingInstances": false,
		"ResetInstanceEnvironmentRuns":       false,
		"TouchInstanceEnvironmentRollout":    false,
		"ListQueuedImageBuilds":              false,
		"ListPlatformImageBuilds":            false,
		"ListImageBuilderNodes":              false,
		"CountActiveImageBuildsByTenant":     false,
		"DeleteTargetNode":                   false,
		"ListScheduledWakes":                 false,
		"RecordOperationNodeResult":          false,
		"RecordOperationProviderResult":      false,
		"GetInstanceTunnelIdentity":          false,
	}
	for _, file := range files {
		raw, err := os.ReadFile(file) //nolint:gosec // 测试读取仓库内的查询文件
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range regexp.MustCompile(`(?m)^-- name: `).Split(string(raw), -1)[1:] {
			q = "-- name: " + q
			name, used, problem := checkQuery(file, q)
			if len(used) == 0 {
				continue
			}
			checked++
			if _, ok := mustScope[name]; ok {
				mustScope[name] = true
				if scopeRE.FindStringSubmatch(q) == nil {
					t.Errorf("%s %s scans across tenants and must declare -- scope:", file, name)
				}
			}
			if problem != "" {
				t.Error(problem)
			}
		}
	}
	for name, seen := range mustScope {
		if !seen {
			t.Errorf("query %s not found", name)
		}
	}
	if checked < 100 {
		t.Fatalf("checked only %d queries; the query parser is broken", checked)
	}

	// 回归：只出现在投影、CASE、RETURNING、ORDER BY、外连接可选侧、标量子查询、否定、可空复合表达式或无关连接条件中的列引用不能充当租户过滤条件。
	for _, bad := range []string{
		"-- name: UnscopedProjectionAndJoin :many\nSELECT i.id, i.tenant_id FROM agent_instances i JOIN projects p ON p.tenant_id = i.tenant_id JOIN tenants t ON t.id = i.tenant_id;\n",
		"-- name: UnscopedProjectionComparison :many\nSELECT (tenant_id = $1) AS ok FROM agent_instances;\n",
		"-- name: UnscopedProjectionCase :many\nSELECT CASE WHEN tenant_id = $1 THEN id END FROM projects;\n",
		"-- name: UnscopedReturningComparison :many\nUPDATE agent_instances SET name = $2 RETURNING (tenant_id = $1);\n",
		"-- name: UnscopedOrderByComparison :many\nSELECT id FROM projects ORDER BY (tenant_id = $1);\n",
		"-- name: UnscopedGroupBy :many\nSELECT tenant_id, count(*) FROM custom_image_builds GROUP BY tenant_id;\n",
		"-- name: UnscopedInsertSelect :exec\nINSERT INTO usage_events (tenant_id, instance_id) SELECT i.tenant_id, i.id FROM agent_instances i;\n",
		"-- name: UnscopedInsertSelectFromTenants :exec\nINSERT INTO projects (id, tenant_id, name, slug, created_by) SELECT id, id, name, slug, $1 FROM tenants;\n",
		"-- name: UnscopedInsertSelectFromUsers :exec\nINSERT INTO usage_events (tenant_id, user_id) SELECT id, id FROM users;\n",
		"-- name: UnscopedInsertValuesWithUnscopedScalarSubquery :exec\nINSERT INTO usage_events (tenant_id, instance_id) VALUES ($1, (SELECT id FROM agent_instances LIMIT 1));\n",
		"-- name: UnscopedOuterWithFilteredScalarSubquery :many\nSELECT a.id, (SELECT count(*) FROM projects p WHERE p.tenant_id = $1) FROM agent_instances a WHERE a.state = 'running';\n",
		"-- name: UnscopedScalarSubqueryInsideFilteredOuter :many\nSELECT p.id, (SELECT count(*) FROM agent_instances) FROM projects p WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedExistsSubqueryInsideFilteredOuter :many\nSELECT p.id FROM projects p WHERE p.tenant_id = $1 AND EXISTS (SELECT 1 FROM agent_instances i WHERE i.project_id = p.id);\n",
		"-- name: UnscopedLeftJoinOptionalSideFilter :many\nSELECT i.id FROM agent_instances i LEFT JOIN projects p ON p.id = i.project_id AND p.tenant_id = $1;\n",
		"-- name: UnscopedLeftOuterJoinOptionalSideFilter :many\nSELECT i.id FROM agent_instances i LEFT OUTER JOIN projects p ON p.id = i.project_id AND p.tenant_id = $1;\n",
		"-- name: UnscopedRightJoinOptionalSideFilter :many\nSELECT i.id FROM projects p RIGHT JOIN agent_instances i ON p.id = i.project_id AND p.tenant_id = $1;\n",
		"-- name: UnscopedFullJoinFilter :many\nSELECT i.id FROM projects p FULL JOIN agent_instances i ON p.tenant_id = $1 AND i.tenant_id = $1;\n",
		"-- name: UnscopedFullJoinWithOneSidedWhere :many\nSELECT p.id, i.id FROM projects p FULL JOIN agent_instances i ON p.id = i.project_id WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedLeftJoinUnconstrainedTenantTable :many\nSELECT p.id, i.id FROM projects p LEFT JOIN agent_instances i ON i.project_id = p.id WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedLeftJoinUnconstrainedButProjectedTenantID :many\nSELECT p.id, i.tenant_id FROM projects p LEFT JOIN agent_instances i ON i.project_id = p.id WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedCrossJoinTenantTable :many\nSELECT p.id, i.id FROM projects p CROSS JOIN agent_instances i WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedCrossJoinProjectedTenantID :many\nSELECT p.id, i.tenant_id FROM projects p CROSS JOIN agent_instances i WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedCommaJoinTenantTable :many\nSELECT p.id, i.id FROM projects p, agent_instances i WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedCommaJoinProjectedTenantID :many\nSELECT p.id, i.tenant_id FROM projects p, agent_instances i WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedCommaJoinFirstTableUnfiltered :many\nSELECT p.id, i.id FROM agent_instances i, projects p WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedInnerJoinOnTrue :many\nSELECT p.id, i.id FROM projects p JOIN agent_instances i ON true WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedInnerJoinOnColumnNotNull :many\nSELECT p.id, i.id FROM projects p JOIN agent_instances i ON i.project_id IS NOT NULL WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedInnerJoinOnForeignKeyWithoutTenantID :many\nSELECT p.id, i.id FROM projects p JOIN agent_instances i ON i.project_id = p.id WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedInnerJoinWithDerivedSubqueryOnTrue :many\nSELECT i.id FROM agent_instances i JOIN (SELECT p.id FROM projects p WHERE p.tenant_id = $1) p ON true;\n",
		"-- name: UnscopedCommaJoinWithDerivedSubquery :many\nSELECT i.id FROM (SELECT p.id FROM projects p WHERE p.tenant_id = $1) p, agent_instances i WHERE p.id IS NOT NULL;\n",
		"-- name: UnscopedCommaJoinAfterNonTenantTable :many\nSELECT i.id FROM users u, agent_instances i WHERE u.id = $1;\n",
		"-- name: UnscopedUpdateFromOtherTable :exec\nUPDATE agent_instances i SET name = $2 FROM projects p WHERE p.tenant_id = $1 AND i.project_id = p.id;\n",
		"-- name: UnscopedDeleteUsingOtherTable :exec\nDELETE FROM agent_instances i USING projects p WHERE p.tenant_id = $1 AND i.project_id = p.id;\n",
		"-- name: UnscopedParenthesizedJoinGroup :many\nSELECT p.id, i.id FROM projects p LEFT JOIN (users u JOIN agent_instances i ON true) ON u.id = p.created_by WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedDuplicateAlias :many\nSELECT p.id FROM projects p JOIN agent_instances p ON true WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedNaturalJoin :many\nSELECT p.id, i.id FROM projects p NATURAL JOIN agent_instances i WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedJoinUsing :many\nSELECT p.id, i.id FROM projects p JOIN agent_instances i USING (id) WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedDataModifyingCTE :exec\nWITH del AS (DELETE FROM capability_assignments WHERE capability_id = $2) DELETE FROM instance_capabilities WHERE tenant_id = $1;\n",
		"-- name: UnscopedCTEJoinedToUnfilteredTenantTable :many\nWITH scoped AS (SELECT id FROM projects WHERE tenant_id = $1) SELECT i.id FROM scoped JOIN agent_instances i ON true;\n",
		"-- name: UnscopedCoalesceParamFallbackToColumn :many\nSELECT p.id FROM projects p WHERE p.tenant_id = COALESCE($1, p.tenant_id);\n",
		"-- name: UnscopedNullifParam :many\nSELECT p.id FROM projects p WHERE p.tenant_id = NULLIF($1, '');\n",
		"-- name: UnscopedCaseParamFallback :many\nSELECT p.id FROM projects p WHERE p.tenant_id = CASE WHEN $1 = '' THEN p.tenant_id ELSE $1 END;\n",
		"-- name: UnscopedColumnEqualityWithoutParam :many\nSELECT id FROM projects WHERE tenant_id = id;\n",
		"-- name: UnscopedNegatedTenantFilter :many\nSELECT id FROM custom_image_builds WHERE NOT (tenant_id = ANY($1::text[]));\n",
		"-- name: UnscopedIsFalseTenantFilter :many\nSELECT id FROM custom_image_builds WHERE (tenant_id = $1) IS FALSE;\n",
		"-- name: UnscopedOptionalNullableTenantFilter :many\nSELECT id FROM custom_image_builds WHERE ($1::text IS NULL OR tenant_id = $1);\n",
		"-- name: UnscopedAndBeforeOrPrecedence :many\nSELECT id FROM projects WHERE tenant_id = $1 AND status = 'active' OR slug = $2;\n",
		"-- name: UnscopedOrDisjunction :many\nSELECT id FROM projects WHERE tenant_id = $1 OR slug = $2;\n",
		"-- name: UnscopedScalarSubqueryRepeatingOuterAliasPredicate :many\nSELECT p.id, (SELECT count(*) FROM agent_instances i WHERE p.tenant_id = $1) FROM projects p WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedScalarSubquerySelfTautology :many\nSELECT p.id, (SELECT count(*) FROM agent_instances i WHERE i.tenant_id = i.tenant_id) FROM projects p WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedCrossJoinedTenantsAliasLeakedToSubquery :many\nSELECT p.id, (SELECT count(*) FROM agent_instances i WHERE i.tenant_id = t.id) FROM projects p CROSS JOIN tenants t WHERE p.tenant_id = $1;\n",
		"-- name: UnscopedInnerJoinedTenantsOnTrueLeakedToSubquery :many\nSELECT p.id FROM projects p JOIN tenants t ON true WHERE p.tenant_id = $1 AND EXISTS (SELECT 1 FROM target_pool_grants g WHERE g.plan_id = t.plan_id);\n",
		"-- name: ShadowedTenantsID :many\nSELECT t.id FROM tenants t WHERE t.id = $1 AND EXISTS (SELECT 1 FROM projects p CROSS JOIN tenants t WHERE p.tenant_id = $1 AND EXISTS (SELECT 1 FROM agent_instances i WHERE i.tenant_id = t.id));\n",
		"-- name: ShadowedTenantTableAlias :many\nSELECT p.id FROM projects p WHERE p.tenant_id = $1 AND EXISTS (SELECT 1 FROM users p JOIN projects q ON q.tenant_id = $1 WHERE EXISTS (SELECT 1 FROM agent_instances i WHERE i.tenant_id = p.id));\n",
		"-- name: ProjectionLineageCTE :many\nWITH c AS (SELECT name AS tenant_id FROM projects WHERE tenant_id = $1) SELECT i.id FROM c JOIN agent_instances i ON i.tenant_id = c.tenant_id;\n",
		"-- name: ProjectionLineageDerivedSubquery :many\nSELECT i.id FROM (SELECT name AS tenant_id FROM projects WHERE tenant_id = $1) c JOIN agent_instances i ON i.tenant_id = c.tenant_id;\n",
		"-- name: ProjectionLineageCorrelatedSubquery :many\nWITH c AS (SELECT name AS tenant_id FROM projects WHERE tenant_id = $1) SELECT (SELECT count(*) FROM agent_instances i WHERE i.tenant_id = c.tenant_id) FROM c;\n",
		"-- name: ProjectionLineageCTEColumnListRename :many\nWITH c(tenant_id) AS (SELECT name FROM projects WHERE tenant_id = $1) SELECT i.id FROM c JOIN agent_instances i ON i.tenant_id = c.tenant_id;\n",
		"-- name: ProjectionLineageDerivedColumnListRename :many\nSELECT i.id FROM (SELECT name FROM projects WHERE tenant_id = $1) AS c(tenant_id) JOIN agent_instances i ON i.tenant_id = c.tenant_id;\n",
		"-- name: ProjectionLineageUnionCTE :many\nWITH c AS (SELECT tenant_id FROM projects WHERE tenant_id = $1 UNION ALL SELECT name AS tenant_id FROM projects WHERE tenant_id = $1) SELECT i.id FROM c JOIN agent_instances i ON i.tenant_id = c.tenant_id;\n",
		"-- name: UnscopedUnionBranch :many\nSELECT id FROM projects WHERE tenant_id = $1 UNION ALL SELECT id FROM projects;\n",
		"-- name: UnscopedCTE :many\nWITH all_rows AS (SELECT id FROM agent_instances), ok AS (SELECT 1 FROM projects WHERE tenant_id = $1) SELECT id FROM all_rows;\n",
		"-- name: SpoofedTenantsCTEName :many\nWITH tenants AS (SELECT id FROM users WHERE id = $1) SELECT p.id FROM tenants t JOIN projects p ON p.tenant_id = t.id WHERE t.id = $1;\n",
		"-- name: ShadowedOuterCTEByUnprojectedInnerCTE :many\nWITH c AS (SELECT id, tenant_id FROM projects WHERE tenant_id = $1) SELECT u.id FROM users u WHERE EXISTS (WITH c AS (SELECT name AS tenant_id FROM projects WHERE tenant_id = $1) SELECT 1 FROM c JOIN agent_instances i ON i.tenant_id = c.tenant_id);\n",
	} {
		if _, _, problem := checkQuery("synthetic.sql", bad); problem == "" {
			t.Fatalf("expected unscoped query to be rejected:\n%s", bad)
		}
	}

	for _, good := range []string{
		"-- name: ChainedScopedCTEs :many\nWITH c1 AS (SELECT id, tenant_id FROM projects WHERE tenant_id = $1), c2 AS (SELECT c1.id, c1.tenant_id FROM c1 JOIN agent_instances i ON i.tenant_id = c1.tenant_id AND i.project_id = c1.id) SELECT id FROM c2;\n",
		"-- name: ChainedThreeScopedCTEs :many\nWITH c1 AS (SELECT id, tenant_id FROM projects WHERE tenant_id = $1), c2 AS (SELECT * FROM c1), c3 AS (SELECT c2.id, c2.tenant_id FROM c2) SELECT i.id FROM c3 JOIN agent_instances i ON i.tenant_id = c3.tenant_id AND i.project_id = c3.id;\n",
		"-- name: OuterCTEReferencedInExistsSubquery :many\nWITH c AS (SELECT id, tenant_id FROM projects WHERE tenant_id = $1) SELECT u.id FROM users u WHERE EXISTS (SELECT 1 FROM c JOIN agent_instances i ON i.tenant_id = c.tenant_id AND i.project_id = c.id WHERE i.owner_id = u.id);\n",
		"-- name: OuterCTEReferencedInDerivedSubquery :many\nWITH c AS (SELECT id, tenant_id FROM projects WHERE tenant_id = $1) SELECT sub.id FROM (SELECT i.id FROM c JOIN agent_instances i ON i.tenant_id = c.tenant_id AND i.project_id = c.id) sub;\n",
		"-- name: CorrelatedSubqueryNestedWithCTE :many\nSELECT p.id FROM projects p WHERE p.tenant_id = $1 AND EXISTS (WITH ic AS (SELECT i.id FROM agent_instances i WHERE i.tenant_id = p.tenant_id AND i.project_id = p.id) SELECT 1 FROM ic);\n",
	} {
		if _, _, problem := checkQuery("synthetic.sql", good); problem != "" {
			t.Fatalf("expected valid scoped CTE query to be accepted, got %q:\n%s", problem, good)
		}
	}

	_, ok, _, _, unseededTenantsID, _ := evaluateBranchTenantScope(
		"SELECT p.id FROM projects p CROSS JOIN tenants t WHERE p.tenant_id = $1",
		tenantTables, nil, nil, nil, nil, 0, nil, nil,
	)
	if !ok || len(unseededTenantsID) != 0 {
		t.Fatalf("unconstrained tenants alias must not be exported, got ok=%v aliases=%v", ok, unseededTenantsID)
	}
	_, ok, _, _, seededTenantsID, _ := evaluateBranchTenantScope(
		"SELECT p.id FROM projects p JOIN tenants t ON t.id = p.tenant_id WHERE p.tenant_id = $1",
		tenantTables, nil, nil, nil, nil, 0, nil, nil,
	)
	if !ok || !seededTenantsID["t"] {
		t.Fatalf("tenant-joined tenants alias should be exported, got ok=%v aliases=%v", ok, seededTenantsID)
	}
}
