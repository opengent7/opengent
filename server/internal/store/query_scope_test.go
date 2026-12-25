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

var queryScopes = []string{"platform", "user", "credential", "identity", "public"}

var (
	sqlSubqueryStartRE   = regexp.MustCompile(`(?is)^\(\s*(SELECT|WITH|INSERT|UPDATE|DELETE)\b`)
	sqlAnySubqRE         = regexp.MustCompile(`(?i)\(__subq_(\d+)__\)`)
	sqlStopAliasKeywords = []string{
		"WHERE", "JOIN", "LEFT", "RIGHT", "INNER", "FULL", "CROSS", "ON", "SET", "VALUES", "USING",
		"GROUP", "ORDER", "LIMIT", "OFFSET", "RETURNING", "HAVING", "UNION", "INTERSECT", "EXCEPT", "FOR", "WINDOW",
	}
	sqlStopWhereKeywords  = []string{"GROUP", "ORDER", "LIMIT", "OFFSET", "RETURNING", "HAVING", "WINDOW", "FOR", "ON"}
	sqlStopOnKeywords     = []string{"JOIN", "LEFT", "RIGHT", "INNER", "FULL", "CROSS", "WHERE", "GROUP", "ORDER", "LIMIT", "OFFSET", "RETURNING", "HAVING", "WINDOW", "FOR"}
	sqlJoinOuterKeywords  = []string{"LEFT", "RIGHT", "FULL", "OUTER", "NATURAL", "JOIN"}
	sqlStopTailKeywords   = []string{"WHERE", "GROUP", "ORDER", "LIMIT", "OFFSET", "RETURNING", "HAVING", "WINDOW", "FOR", ";"}
	sqlJoinModKeywords    = []string{"LEFT", "RIGHT", "FULL", "INNER", "CROSS", "OUTER", "NATURAL"}
	sqlStopSelectKeywords = []string{"FROM", "WHERE", "GROUP", "ORDER", "LIMIT", "OFFSET", "HAVING", "WINDOW", "FOR", ";"}
	sqlNonAliasKeywords   = []string{"NULL", "TRUE", "FALSE", "UNKNOWN", "END", "ASC", "DESC"}
	insertTenantColRE     = regexp.MustCompile(`(?is)^\s*INSERT\s+INTO\s+\w+\s*\([^)]*\btenant_id\b[^)]*\)`)

	sqlPureParamPat = `(?:\$\d+|sqlc\.(?:n?arg)\s*\(\s*''\s*\)|@[a-z_][a-z0-9_]*)(?:\s*::\s*[a-z_][a-z0-9_]*(?:\s*\[\s*\])?)*`
	sqlTypeCastPat  = `(?:\s*::\s*[a-z_][a-z0-9_]*(?:\s*\[\s*\])?)*`

	sqlSubqSegRE         = regexp.MustCompile(`(?i)^(?:LATERAL\s+)?\(__subq_(\d+)__\)(?:\s+(?:AS\s+)?([A-Za-z_]\w*))?(.*)$`)
	sqlTableSegRE        = regexp.MustCompile(`(?i)^(?:LATERAL\s+|ONLY\s+)?([A-Za-z_]\w*)(?:\s*\([^)]*\))?(?:\s+(?:AS\s+)?([A-Za-z_]\w*))?(.*)$`)
	sqlUpdateHeadRE      = regexp.MustCompile(`(?i)^\s*(?:WITH\b.*?\)\s*)?UPDATE\s+(?:ONLY\s+)?([A-Za-z_]\w*)(?:\s+(?:AS\s+)?([A-Za-z_]\w*))?`)
	sqlTrailTypeCastRE   = regexp.MustCompile(`(?is)` + sqlTypeCastPat + `$`)
	sqlProjColNameRE     = regexp.MustCompile(`(?i)^(?:[A-Za-z_]\w*\s*\.\s*)?([A-Za-z_]\w*)$`)
	sqlPureExprRE        = regexp.MustCompile(`(?is)^(?:` + sqlPureParamPat + `|app_(?:tenant_id|pool_tenant)\s*\(\s*\))$`)
	sqlQualTenantColRE   = regexp.MustCompile(`(?is)^([A-Za-z_]\w*)\s*\.\s*tenant_id` + sqlTypeCastPat + `$`)
	sqlQualIDColRE       = regexp.MustCompile(`(?is)^([A-Za-z_]\w*)\s*\.\s*id` + sqlTypeCastPat + `$`)
	sqlUnqualTenantColRE = regexp.MustCompile(`(?is)^tenant_id` + sqlTypeCastPat + `$`)
	sqlStarAliasRE       = regexp.MustCompile(`(?i)^([A-Za-z_]\w*)\s*\.\s*\*$`)

	sqlDirectEqLHSRE = regexp.MustCompile(`(?is)^(?:([A-Za-z_]\w*)\.)?(tenant_id|id|slug)` + sqlTypeCastPat + `\s*=\s*` + sqlPureParamPat + `$`)
	sqlDirectEqRHSRE = regexp.MustCompile(`(?is)^` + sqlPureParamPat + `\s*=\s*(?:([A-Za-z_]\w*)\.)?(tenant_id|id|slug)` + sqlTypeCastPat + `$`)
	sqlDirectAnyRE   = regexp.MustCompile(`(?is)^(?:([A-Za-z_]\w*)\.)?tenant_id` + sqlTypeCastPat + `\s*=\s*ANY\s*\(\s*` + sqlPureParamPat + `\s*\)$`)
	sqlDirectInRE    = regexp.MustCompile(`(?is)^(?:([A-Za-z_]\w*)\.)?tenant_id` + sqlTypeCastPat + `\s+IN\s*\(\s*` + sqlPureParamPat + `(?:\s*,\s*` + sqlPureParamPat + `)*\s*\)$`)
	sqlDirectFnLHSRE = regexp.MustCompile(`(?is)^(?:([A-Za-z_]\w*)\.)?tenant_id` + sqlTypeCastPat + `\s*=\s*app_(?:tenant_id|pool_tenant)\s*\(\s*\)$`)
	sqlDirectFnRHSRE = regexp.MustCompile(`(?is)^app_(?:tenant_id|pool_tenant)\s*\(\s*\)\s*=\s*(?:([A-Za-z_]\w*)\.)?tenant_id` + sqlTypeCastPat + `$`)
	sqlColEqColRE    = regexp.MustCompile(`(?is)^(?:([A-Za-z_]\w*)\.)?(tenant_id|id|plan_id)` + sqlTypeCastPat + `\s*=\s*(?:([A-Za-z_]\w*)\.)?(tenant_id|id|plan_id)` + sqlTypeCastPat + `$`)

	sqlIntoTableRE  = regexp.MustCompile(`(?i)\bINTO\s+(?:ONLY\s+)?(\w+)\b`)
	sqlQuerySplitRE = regexp.MustCompile(`(?m)^-- name: `)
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

func isSQLWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func isSQLAlphaUnder(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isSQLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func isSQLPunct(b byte) bool {
	return b == '(' || b == ')' || b == ',' || b == ';'
}

func isSQLWordStart(tok string) bool {
	return len(tok) > 0 && isSQLAlphaUnder(tok[0])
}

func tokenizeSQL(s string) []string {
	tokens := make([]string, 0, len(s)/4+4)
	for i := 0; i < len(s); {
		b := s[i]
		switch {
		case isSQLPunct(b):
			tokens = append(tokens, s[i:i+1])
			i++
		case isSQLSpace(b):
			j := i + 1
			for j < len(s) && isSQLSpace(s[j]) {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
		case isSQLAlphaUnder(b):
			j := i + 1
			for j < len(s) && isSQLWordByte(s[j]) {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
		default:
			j := i + 1
			for j < len(s) && !isSQLPunct(s[j]) && !isSQLSpace(s[j]) && (!isSQLAlphaUnder(s[j]) || isSQLWordByte(s[j-1])) {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
		}
	}
	return tokens
}

func splitSetOps(block string) []string {
	var (
		parts []string
		cur   strings.Builder
		depth int
	)
	for _, tok := range tokenizeSQL(block) {
		switch {
		case tok == "(":
			depth++
			cur.WriteString(tok)
		case tok == ")":
			depth = max(0, depth-1)
			cur.WriteString(tok)
		case depth == 0 && (strings.EqualFold(tok, "UNION") || strings.EqualFold(tok, "INTERSECT") || strings.EqualFold(tok, "EXCEPT")):
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteString(tok)
		}
	}
	return append(parts, cur.String())
}

func extractFilterClauses(branch string) string {
	var (
		buf              strings.Builder
		depth            int
		mode             string
		prevWord         string
		inInnerJoin      bool
		outerJoinPending bool
	)
	for _, tok := range tokenizeSQL(branch) {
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
			case up == "LEFT" || up == "RIGHT" || up == "FULL":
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
			case mode == "WHERE" && slices.Contains(sqlStopWhereKeywords, up):
				mode = ""
			case mode == "ON" && slices.Contains(sqlStopOnKeywords, up):
				mode = ""
			case mode != "":
				buf.WriteString(tok)
			}
			if isSQLWordStart(tok) {
				if !slices.Contains(sqlJoinOuterKeywords, up) {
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
	tokens := tokenizeSQL(branch)

	firstWord := ""
	for _, tok := range tokens {
		if isSQLWordStart(tok) {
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
			case depth == 0 && (section == "FROM" || section == "USING") && slices.Contains(sqlStopTailKeywords, up):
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
			} else if inFrom && slices.Contains(sqlStopTailKeywords, up) {
				return buf.String()
			} else if inFrom {
				buf.WriteString(tok)
			}
			if isSQLWordStart(tok) {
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
	tokens := tokenizeSQL(tail)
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
		if slices.Contains(sqlJoinModKeywords, up) {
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
	if m := sqlSubqSegRE.FindStringSubmatch(s); m != nil {
		if strings.HasPrefix(strings.TrimSpace(m[3]), "(") {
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
	m := sqlTableSegRE.FindStringSubmatch(s)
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
	if up := sqlUpdateHeadRE.FindStringSubmatch(branch); up != nil {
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
	var (
		buf      strings.Builder
		depth    int
		inWhere  bool
		prevWord string
	)
	for _, tok := range tokenizeSQL(branch) {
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
			case inWhere && slices.Contains(sqlStopWhereKeywords, up):
				inWhere = false
			case inWhere:
				buf.WriteString(tok)
			}
			if isSQLWordStart(tok) {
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
	for _, tok := range tokenizeSQL(s) {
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

func matchesAlias(qual, alias string, allowUnqualified bool) bool {
	if qual == "" {
		return allowUnqualified
	}
	return strings.EqualFold(qual, alias)
}

func parseColEqCol(a string) (lhsAlias, lhsCol, rhsAlias, rhsCol string, ok bool) {
	m := sqlColEqColRE.FindStringSubmatch(a)
	if m == nil {
		return "", "", "", "", false
	}
	return strings.ToLower(m[1]), strings.ToLower(m[2]), strings.ToLower(m[3]), strings.ToLower(m[4]), true
}

func atomDirectlySeedsTenantAlias(
	atom, alias, table string, allowUnqualified bool,
	localAll, ancTenants, ancTenantsID map[string]bool,
) bool {
	a := trimOuterParens(atom)
	if m := sqlDirectEqLHSRE.FindStringSubmatch(a); m != nil && strings.EqualFold(m[2], "tenant_id") && matchesAlias(m[1], alias, allowUnqualified) {
		return true
	}
	if m := sqlDirectEqRHSRE.FindStringSubmatch(a); m != nil && strings.EqualFold(m[2], "tenant_id") && matchesAlias(m[1], alias, allowUnqualified) {
		return true
	}
	if m := sqlDirectAnyRE.FindStringSubmatch(a); m != nil && matchesAlias(m[1], alias, allowUnqualified) {
		return true
	}
	if m := sqlDirectInRE.FindStringSubmatch(a); m != nil && matchesAlias(m[1], alias, allowUnqualified) {
		return true
	}
	if m := sqlDirectFnLHSRE.FindStringSubmatch(a); m != nil && matchesAlias(m[1], alias, allowUnqualified) {
		return true
	}
	if m := sqlDirectFnRHSRE.FindStringSubmatch(a); m != nil && matchesAlias(m[1], alias, allowUnqualified) {
		return true
	}

	lhsAlias, lhsCol, rhsAlias, rhsCol, ok := parseColEqCol(a)
	if !ok {
		return false
	}
	matchCorr := func(selfAlias, selfCol, otherAlias, otherCol string) bool {
		if otherAlias == "" || localAll[otherAlias] || !matchesAlias(selfAlias, alias, allowUnqualified) {
			return false
		}
		if selfCol == "tenant_id" && ((otherCol == "tenant_id" && ancTenants[otherAlias]) || (otherCol == "id" && ancTenantsID[otherAlias])) {
			return true
		}
		return table == "target_pool_grants" && selfCol == "plan_id" && otherCol == "plan_id" && ancTenantsID[otherAlias]
	}
	return matchCorr(lhsAlias, lhsCol, rhsAlias, rhsCol) || matchCorr(rhsAlias, rhsCol, lhsAlias, lhsCol)
}

func refExposesScopedTenantID(r branchTableRef, blockProjectsTenantID []bool, selfSubqIdx int) bool {
	if r.isTenant {
		return true
	}
	return r.subqIdx >= 0 && !r.cteExplicitCols && r.subqIdx != selfSubqIdx && r.subqIdx < len(blockProjectsTenantID) && blockProjectsTenantID[r.subqIdx]
}

func extractSelectProjectionItems(branch string) ([]string, bool) {
	tokens := tokenizeSQL(branch)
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
			if slices.Contains(sqlStopSelectKeywords, up) {
				items = append(items, cur.String())
				return items, true
			}
			if tok == "," {
				items = append(items, cur.String())
				cur.Reset()
				continue
			}
			if isSQLWordStart(tok) {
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
	for _, tok := range tokenizeSQL(item) {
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
	if len(top) >= 3 && top[len(top)-2].upper == "AS" && isSQLWordStart(top[len(top)-1].tok) {
		return strings.TrimSpace(item[:top[len(top)-2].start]), strings.ToLower(top[len(top)-1].tok)
	}
	if len(top) >= 2 && isSQLWordStart(top[len(top)-1].tok) &&
		!slices.Contains(sqlNonAliasKeywords, top[len(top)-1].upper) &&
		!slices.Contains(sqlStopAliasKeywords, top[len(top)-1].upper) {
		prev := top[len(top)-2].tok
		if prev == ")" || isSQLWordStart(prev) || strings.HasSuffix(prev, "'") || strings.HasPrefix(prev, "$") {
			return strings.TrimSpace(item[:top[len(top)-1].start]), strings.ToLower(top[len(top)-1].tok)
		}
	}
	stripped := sqlTrailTypeCastRE.ReplaceAllString(trimOuterParens(item), "")
	if m := sqlProjColNameRE.FindStringSubmatch(strings.TrimSpace(stripped)); m != nil {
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
		if sm := sqlStarAliasRE.FindStringSubmatch(it); sm != nil {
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
		if sqlPureExprRE.MatchString(e) {
			sawValid = true
			continue
		}
		if qm := sqlQualTenantColRE.FindStringSubmatch(e); qm != nil {
			a := strings.ToLower(qm[1])
			if r, exists := refsByAlias[a]; exists && !r.optional && seeded[a] && refExposesScopedTenantID(r, blockProjectsTenantID, maxSubqIdx) {
				sawValid = true
				continue
			}
			return false
		}
		if im := sqlQualIDColRE.FindStringSubmatch(e); im != nil {
			a := strings.ToLower(im[1])
			if r, exists := refsByAlias[a]; exists && !r.optional && seeded[a] && r.isTenants {
				sawValid = true
				continue
			}
			return false
		}
		if sqlUnqualTenantColRE.MatchString(e) && len(refs) == 1 && !refs[0].optional && seeded[refs[0].alias] &&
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
	lhsAlias, lhsCol, rhsAlias, rhsCol, ok := parseColEqCol(trimOuterParens(atom))
	if !ok {
		return false
	}
	matchPeer := func(selfAlias, selfCol, peerAlias, peerCol string) bool {
		if peerAlias == "" || peerAlias == ref.alias || !seeded[peerAlias] || !matchesAlias(selfAlias, ref.alias, allowUnqualified) {
			return false
		}
		peerRef, hasPeerRef := refsByAlias[peerAlias]
		if !hasPeerRef {
			return false
		}
		switch {
		case peerRef.isTenants:
			if selfCol == "tenant_id" && peerCol == "id" {
				return true
			}
			return ref.table == "target_pool_grants" && selfCol == "plan_id" && peerCol == "plan_id"
		case refExposesScopedTenantID(peerRef, blockProjectsTenantID, maxSubqIdx):
			return selfCol == "tenant_id" && peerCol == "tenant_id"
		default:
			return false
		}
	}
	return matchPeer(lhsAlias, lhsCol, rhsAlias, rhsCol) || matchPeer(rhsAlias, rhsCol, lhsAlias, lhsCol)
}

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
			if predicateHolds(preds, func(atom string) bool {
				a := trimOuterParens(atom)
				if m := sqlDirectEqLHSRE.FindStringSubmatch(a); m != nil && m[1] != "" && strings.EqualFold(m[1], r.alias) && (strings.EqualFold(m[2], "id") || strings.EqualFold(m[2], "slug")) {
					return true
				}
				if m := sqlDirectEqRHSRE.FindStringSubmatch(a); m != nil && m[1] != "" && strings.EqualFold(m[1], r.alias) && (strings.EqualFold(m[2], "id") || strings.EqualFold(m[2], "slug")) {
					return true
				}
				lhsAlias, lhsCol, rhsAlias, rhsCol, ok := parseColEqCol(a)
				if !ok {
					return false
				}
				matchAnc := func(selfAlias, selfCol, ancAlias, ancCol string) bool {
					if selfAlias == "" || ancAlias == "" || localAll[ancAlias] || selfCol != "id" || !strings.EqualFold(selfAlias, r.alias) {
						return false
					}
					return (ancCol == "tenant_id" && ancTenants[ancAlias]) || (ancCol == "id" && ancTenantsID[ancAlias])
				}
				return matchAnc(lhsAlias, lhsCol, rhsAlias, rhsCol) || matchAnc(rhsAlias, rhsCol, lhsAlias, lhsCol)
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

	for {
		changed := false
		for _, r := range refs {
			if r.optional || seeded[r.alias] {
				continue
			}
			if r.isTenants {
				if predicateHolds(preds, func(atom string) bool {
					lhsAlias, lhsCol, rhsAlias, rhsCol, ok := parseColEqCol(trimOuterParens(atom))
					if !ok {
						return false
					}
					matchPeer := func(selfAlias, selfCol, peerAlias, peerCol string) bool {
						if selfAlias == "" || peerAlias == "" || peerAlias == r.alias || !seeded[peerAlias] || selfCol != "id" || !strings.EqualFold(selfAlias, r.alias) {
							return false
						}
						peerRef, ok := refsByAlias[peerAlias]
						if !ok {
							return false
						}
						switch {
						case peerRef.isTenants:
							return peerCol == "id"
						case refExposesScopedTenantID(peerRef, blockProjectsTenantID, maxSubqIdx):
							return peerCol == "tenant_id"
						default:
							return false
						}
					}
					return matchPeer(lhsAlias, lhsCol, rhsAlias, rhsCol) || matchPeer(rhsAlias, rhsCol, lhsAlias, lhsCol)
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
			for i := 0; i < len(tail); {
				if !isSQLWordByte(tail[i]) {
					i++
					continue
				}
				j := i + 1
				for j < len(tail) && isSQLWordByte(tail[j]) {
					j++
				}
				lw := strings.ToLower(tail[i:j])
				if tenantTables[lw] {
					seenTbl[lw] = true
					reads = true
				}
				i = j
			}
			for _, m := range sqlIntoTableRE.FindAllStringSubmatch(br, -1) {
				lw := strings.ToLower(m[1])
				if tenantTables[lw] {
					seenTbl[lw] = true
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
	cteDefRE := regexp.MustCompile(`(?i)\b([A-Za-z_]\w*)(\s*\([^)]*\))?\s+AS\s+(?:(?:NOT\s+)?MATERIALIZED\s+)?\(__subq_(\d+)__\)`)

	checkQuery := func(file, q string) (string, []string, string) {
		name := nameRE.FindStringSubmatch(q)[1]
		body := stripSQLCommentsAndStrings(q)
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

		type preppedBranch struct {
			sql            string
			used           []string
			reads          bool
			hasFrom        bool
			isInsertNoFrom bool
		}
		preppedBlocks := make([][]preppedBranch, len(blocks))
		usedSet := map[string]bool{}
		readsTenantTable := false
		hasAnyFrom := false
		blockUsesTenant := make([]bool, len(blocks))
		for idx, b := range blocks {
			branches := splitSetOps(b)
			pb := make([]preppedBranch, len(branches))
			for bi, br := range branches {
				u, r := usedTablesInBlock(br, cteSubqsByBlock[idx], cteExplicitColsByBlock[idx])
				hf := strings.TrimSpace(extractFromTail(br)) != ""
				pb[bi] = preppedBranch{
					sql:            br,
					used:           u,
					reads:          r,
					hasFrom:        hf,
					isInsertNoFrom: len(u) > 0 && !r && !hf && insertTenantColRE.MatchString(br),
				}
				if len(u) > 0 {
					blockUsesTenant[idx] = true
					for _, tName := range u {
						usedSet[tName] = true
					}
				}
				if r {
					readsTenantTable = true
				}
				if hf {
					hasAnyFrom = true
				}
			}
			preppedBlocks[idx] = pb
		}
		if len(usedSet) == 0 {
			return name, nil, ""
		}
		used := make([]string, 0, len(usedSet))
		for tName := range usedSet {
			used = append(used, tName)
		}
		scope := scopeRE.FindStringSubmatch(q)
		isSingleTenantInsert := insertTenantColRE.MatchString(body) && !readsTenantTable && !hasAnyFrom

		evalBlock := func(
			idx int, blockFiltered, blockProjectsTenantID []bool,
			ancTenants, ancTenantsID map[string]bool,
		) (bool, bool, map[string]bool, map[string]bool) {
			branches := preppedBlocks[idx]
			blockOK := true
			blockAny := false
			allBranchesProjectTenantID := len(branches) > 0
			declaredInBlock := map[string]bool{}
			ownTenants := map[string]bool{}
			ownTenantsID := map[string]bool{}
			for _, br := range branches {
				if br.isInsertNoFrom {
					blockAny = true
					allBranchesProjectTenantID = false
					continue
				}
				usesTenant, allScoped, projTenantID, tAliases, tnAliases, declAliases := evaluateBranchTenantScope(
					br.sql, tenantTables, cteSubqsByBlock[idx], cteExplicitColsByBlock[idx],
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
				if usesTenant || len(br.used) > 0 {
					blockOK = false
				}
			}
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

		aliasMapEqual := func(a, b map[string]bool) bool {
			if len(a) != len(b) {
				return false
			}
			for k, v := range a {
				if b[k] != v {
					return false
				}
			}
			return true
		}

		blockFiltered := make([]bool, len(blocks))
		blockProjectsTenantID := make([]bool, len(blocks))
		blockScopedTenants := make([]map[string]bool, len(blocks))
		blockScopedTenantsID := make([]map[string]bool, len(blocks))
		inAncTenants := make([]map[string]bool, len(blocks))
		inAncTenantsID := make([]map[string]bool, len(blocks))
		for idx := range blocks {
			ok, proj, tAliases, tnAliases := evalBlock(idx, blockFiltered, blockProjectsTenantID, nil, nil)
			blockFiltered[idx] = ok
			blockProjectsTenantID[idx] = proj
			blockScopedTenants[idx] = tAliases
			blockScopedTenantsID[idx] = tnAliases
		}

		if len(blocks) > 1 {
			for range max(2, len(blocks)) {
				changed := false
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
					if !aliasMapEqual(inAncTenants[idx], ancT) || !aliasMapEqual(inAncTenantsID[idx], ancTN) {
						changed = true
					}
					inAncTenants[idx] = ancT
					inAncTenantsID[idx] = ancTN
					ok, proj, tAliases, tnAliases := evalBlock(
						idx, blockFiltered, blockProjectsTenantID, ancT, ancTN,
					)
					if ok != blockFiltered[idx] || proj != blockProjectsTenantID[idx] ||
						!aliasMapEqual(tAliases, blockScopedTenants[idx]) || !aliasMapEqual(tnAliases, blockScopedTenantsID[idx]) {
						changed = true
					}
					blockFiltered[idx] = ok
					blockProjectsTenantID[idx] = proj
					blockScopedTenants[idx] = tAliases
					blockScopedTenantsID[idx] = tnAliases
				}
				for idx := range blocks {
					ok, proj, tAliases, tnAliases := evalBlock(idx, blockFiltered, blockProjectsTenantID, inAncTenants[idx], inAncTenantsID[idx])
					if ok != blockFiltered[idx] || proj != blockProjectsTenantID[idx] ||
						!aliasMapEqual(tAliases, blockScopedTenants[idx]) || !aliasMapEqual(tnAliases, blockScopedTenantsID[idx]) {
						changed = true
					}
					blockFiltered[idx] = ok
					blockProjectsTenantID[idx] = proj
					blockScopedTenants[idx] = tAliases
					blockScopedTenantsID[idx] = tnAliases
				}
				if !changed {
					break
				}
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
		for _, q := range sqlQuerySplitRE.Split(string(raw), -1)[1:] {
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
		"-- name: BlockCommentSpoofedWhere :many\nSELECT id FROM projects /* WHERE tenant_id = $1 */;\n",
		"-- name: NestedBlockCommentSpoofedWhere :many\nSELECT id FROM projects /* outer /* inner */ WHERE tenant_id = $1 */;\n",
		"-- name: StringDashCommentSmuggle :many\nSELECT id FROM projects WHERE name = '--' OR true; -- AND tenant_id = $1\n",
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
		"-- name: StringWithBlockCommentTokenAndValidWhere :many\nSELECT id FROM projects WHERE name = '/*' AND tenant_id = $1;\n",
		"-- name: BlockCommentWithApostropheAndValidWhere :many\nSELECT id FROM projects WHERE /* don't break */ tenant_id = $1;\n",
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

var sqlTrailingBoolCastRE = regexp.MustCompile(`(?is)::\s*bool(?:ean)?\s*$`)

func isSingleParenGroup(s string) bool {
	if len(s) < 2 || s[0] != '(' || s[len(s)-1] != ')' {
		return false
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 && i < len(s)-1 {
				return false
			}
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

func isNullSafeBoolExpr(expr string) bool {
	s := trimOuterParens(strings.TrimSpace(expr))
	if s == "" {
		return false
	}
	up := strings.ToUpper(s)
	if up == "TRUE" || up == "FALSE" {
		return true
	}
	if orParts := splitTopLevelKeyword(s, "OR"); len(orParts) > 1 {
		for _, p := range orParts {
			if !isNullSafeBoolExpr(p) {
				return false
			}
		}
		return true
	}
	if andParts := splitTopLevelKeyword(s, "AND"); len(andParts) > 1 {
		for _, p := range andParts {
			if !isNullSafeBoolExpr(p) {
				return false
			}
		}
		return true
	}
	if len(s) > 4 && strings.EqualFold(s[:3], "NOT") && (isSQLSpace(s[3]) || s[3] == '(') {
		return isNullSafeBoolExpr(s[3:])
	}
	if len(s) > 6 && strings.EqualFold(s[:6], "EXISTS") {
		rest := strings.TrimSpace(s[6:])
		if isSingleParenGroup(rest) {
			return true
		}
	}
	if len(s) > 9 && strings.EqualFold(s[:8], "COALESCE") {
		rest := strings.TrimSpace(s[8:])
		if isSingleParenGroup(rest) {
			inner := rest[1 : len(rest)-1]
			var lastArg strings.Builder
			depth := 0
			for _, tok := range tokenizeSQL(inner) {
				switch tok {
				case "(":
					depth++
					lastArg.WriteString(tok)
				case ")":
					depth = max(0, depth-1)
					lastArg.WriteString(tok)
				case ",":
					if depth == 0 {
						lastArg.Reset()
					} else {
						lastArg.WriteString(tok)
					}
				default:
					lastArg.WriteString(tok)
				}
			}
			tail := strings.ToUpper(trimOuterParens(strings.TrimSpace(lastArg.String())))
			if tail == "TRUE" || tail == "FALSE" {
				return true
			}
		}
	}
	var topWords []string
	depth := 0
	for _, tok := range tokenizeSQL(s) {
		switch tok {
		case "(":
			depth++
		case ")":
			depth = max(0, depth-1)
		default:
			if depth == 0 && strings.TrimSpace(tok) != "" {
				topWords = append(topWords, strings.ToUpper(tok))
			}
		}
	}
	for i := 0; i < len(topWords); i++ {
		if topWords[i] != "IS" {
			continue
		}
		j := i + 1
		if j < len(topWords) && topWords[j] == "NOT" {
			j++
		}
		if j >= len(topWords) {
			continue
		}
		switch topWords[j] {
		case "NULL", "TRUE", "FALSE", "UNKNOWN":
			return true
		case "DISTINCT":
			if j+1 < len(topWords) && topWords[j+1] == "FROM" {
				return true
			}
		}
	}
	return false
}

func checkBooleanProjectionsNullSafe(file, q string) []string {
	nameRE := regexp.MustCompile(`^-- name: (\w+)`)
	name := "<unknown>"
	if m := nameRE.FindStringSubmatch(q); m != nil {
		name = m[1]
	}
	body := stripSQLCommentsAndStrings(q)
	blocks := extractSQLBlocks(body)
	var problems []string
	for _, b := range blocks {
		for _, br := range splitSetOps(b) {
			items, ok := extractSelectProjectionItems(br)
			if !ok {
				continue
			}
			for _, item := range items {
				expr, _ := splitProjectionAlias(item)
				loc := sqlTrailingBoolCastRE.FindStringIndex(expr)
				if loc == nil {
					continue
				}
				inner := strings.TrimSpace(expr[:loc[0]])
				if !isNullSafeBoolExpr(inner) {
					problems = append(problems, fmt.Sprintf("%s %s: nullable ::boolean projection %q must use IS [NOT] DISTINCT FROM / IS [NOT] NULL / EXISTS / coalesce(..., false)", file, name, strings.TrimSpace(item)))
				}
			}
		}
	}
	return problems
}

func TestSQLBooleanProjectionsNullSafe(t *testing.T) {
	files, err := filepath.Glob("queries/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("no query files: %v", err)
	}
	checked := 0
	for _, file := range files {
		raw, err := os.ReadFile(file) //nolint:gosec // 测试读取仓库内的查询文件
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range sqlQuerySplitRE.Split(string(raw), -1)[1:] {
			q = "-- name: " + q
			checked++
			for _, p := range checkBooleanProjectionsNullSafe(file, q) {
				t.Error(p)
			}
		}
	}
	if checked < 100 {
		t.Fatalf("checked only %d queries", checked)
	}

	for _, bad := range []string{
		"-- name: NullableEq :many\nSELECT (cost_status = 'subscription')::boolean AS subscription FROM llm_usage_hourly;\n",
		"-- name: NullableNeq :many\nSELECT (cost_status <> 'x')::boolean AS flag FROM llm_usage_hourly;\n",
		"-- name: NullableBareCol :many\nSELECT (enabled)::boolean AS flag FROM foo;\n",
		"-- name: NullableJsonKey :many\nSELECT (meta ->> 'enabled')::boolean AS flag FROM foo;\n",
		"-- name: NullableCoalesceNonBoolDefault :many\nSELECT coalesce(flag, other_flag)::boolean AS flag FROM foo;\n",
		"-- name: NullableCompoundAnd :many\nSELECT (a = 'x' AND EXISTS (SELECT 1 FROM b))::boolean AS ok FROM foo;\n",
	} {
		if probs := checkBooleanProjectionsNullSafe("synthetic.sql", bad); len(probs) == 0 {
			t.Fatalf("expected nullable ::boolean projection to be rejected:\n%s", bad)
		}
	}

	for _, good := range []string{
		"-- name: SafeIsNotDistinctFrom :many\nSELECT (cost_status IS NOT DISTINCT FROM 'subscription')::boolean AS subscription FROM llm_usage_hourly;\n",
		"-- name: SafeIsNotNull :many\nSELECT (secret_id IS NOT NULL)::boolean AS has_credential FROM foo;\n",
		"-- name: SafeCoalesceFalse :many\nSELECT coalesce(ta.enabled, false)::boolean AS enabled FROM foo;\n",
		"-- name: SafeExists :one\nSELECT EXISTS (SELECT 1 FROM foo WHERE id = $1)::boolean;\n",
		"-- name: SafeCompound :many\nSELECT (h.restart_op_id IS DISTINCT FROM '' AND EXISTS (SELECT 1 FROM operations o WHERE o.id = h.restart_op_id))::boolean AS active FROM foo h;\n",
		"-- name: SafeIsTrue :many\nSELECT ((meta ->> 'enabled')::boolean IS TRUE)::boolean AS flag FROM foo;\n",
	} {
		if probs := checkBooleanProjectionsNullSafe("synthetic.sql", good); len(probs) > 0 {
			t.Fatalf("expected null-safe ::boolean projection to be accepted, got %v:\n%s", probs, good)
		}
	}
}

func TestTokenizeSQLLossless(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{in: "1e5", want: []string{"1e5"}},
		{in: "0xff", want: []string{"0xff"}},
		{in: "$1a", want: []string{"$1a"}},
		{in: "1_000", want: []string{"1_000"}},
		{in: "1a_b2c", want: []string{"1a_b2c"}},
		{in: "1.2e-5", want: []string{"1.2e-5"}},
		{in: "1e5::int", want: []string{"1e5::", "int"}},
		{in: "1=a", want: []string{"1=", "a"}},
		{in: "1+a", want: []string{"1+", "a"}},
		{in: "1e5 AS n", want: []string{"1e5", " ", "AS", " ", "n"}},
		{in: "1e5,2_000)", want: []string{"1e5", ",", "2_000", ")"}},
		{in: "t1.tenant_id = $1", want: []string{"t1", ".", "tenant_id", " ", "=", " ", "$1"}},
	}
	for _, tc := range cases {
		got := tokenizeSQL(tc.in)
		if !slices.Equal(got, tc.want) {
			t.Errorf("tokenizeSQL(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if joined := strings.Join(got, ""); joined != tc.in {
			t.Errorf("tokenizeSQL(%q) dropped or changed characters: joined=%q", tc.in, joined)
		}
	}
	expr, outName := splitProjectionAlias("1e5 AS n")
	if expr != "1e5" || outName != "n" {
		t.Fatalf("splitProjectionAlias(%q) = (%q, %q), want (%q, %q)", "1e5 AS n", expr, outName, "1e5", "n")
	}
}
