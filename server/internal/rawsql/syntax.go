package rawsql

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/rusmanplatd/goravel-lsp/internal/indexer"
)

var (
	topStmtRe       = regexp.MustCompile(`(?is)^\s*(SELECT|INSERT|UPDATE|DELETE|WITH)\b`)
	danglingCommaRe = regexp.MustCompile(`(?i),\s*(?:\b(?:FROM|WHERE|GROUP\s+BY|ORDER\s+BY|HAVING|LIMIT|OFFSET|SET|VALUES|RETURNING|UNION|EXCEPT|INTERSECT)\b|\)|$)`)
	emptySelectRe   = regexp.MustCompile(`(?is)\bSELECT\s+(?:DISTINCT\s+)?FROM\b`)
	trailingClause  = regexp.MustCompile(`(?is)\b(SELECT|FROM|WHERE|JOIN|ON|SET|VALUES|GROUP\s+BY|ORDER\s+BY|HAVING|LIMIT|OFFSET)\s*$`)
	doubleCommaRe   = regexp.MustCompile(`,\s*,`)
	leadingCommaRe  = regexp.MustCompile(`(?is)(?:\bSELECT(?:\s+DISTINCT)?|\()\s*,`)
	dupOpRe         = regexp.MustCompile(`(?is)\b(AND\s+AND|OR\s+OR|AND\s+OR|OR\s+AND)\b`)
)

func checkSQLSyntax(sql string, dynamic bool) []Issue {
	var out []Issue
	if strings.TrimSpace(sql) == "" {
		return nil
	}

	noComments := maskSQLComments(sql)

	// 1. Check balanced quotes, dollar-quoted strings, and parentheses
	inSingle := false
	inSingleEscape := false
	inDouble := false
	dollarTag := ""
	quoteStart := -1
	var parenStack []int

	for i := 0; i < len(noComments); i++ {
		c := noComments[i]
		if dollarTag != "" {
			if c == '$' && strings.HasPrefix(noComments[i:], dollarTag) {
				i += len(dollarTag) - 1
				dollarTag = ""
			}
			continue
		}
		if inSingle {
			if inSingleEscape && c == '\\' {
				i++
				continue
			}
			if c == '\'' {
				if i+1 < len(noComments) && noComments[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
				inSingleEscape = false
			}
			continue
		}
		if inDouble {
			if c == '"' {
				if i+1 < len(noComments) && noComments[i+1] == '"' {
					i++
					continue
				}
				inDouble = false
			}
			continue
		}
		if (c == 'E' || c == 'e') && i+1 < len(noComments) && noComments[i+1] == '\'' && (i == 0 || !isWord(noComments[i-1])) {
			inSingle = true
			inSingleEscape = true
			quoteStart = i + 1
			i++
			continue
		}
		if c == '$' {
			if tag, ok := parseDollarTag(noComments[i:]); ok {
				dollarTag = tag
				quoteStart = i
				i += len(tag) - 1
				continue
			}
		}
		switch c {
		case '\'':
			inSingle = true
			inSingleEscape = false
			quoteStart = i
		case '"':
			inDouble = true
			quoteStart = i
		case '(':
			parenStack = append(parenStack, i)
		case ')':
			if len(parenStack) == 0 {
				out = append(out, Issue{i, i + 1, 1, "SQL syntax error: unexpected closing parenthesis ')'"})
			} else {
				parenStack = parenStack[:len(parenStack)-1]
			}
		}
	}
	if (inSingle || dollarTag != "") && quoteStart >= 0 {
		out = append(out, Issue{quoteStart, quoteStart + 1, 1, "SQL syntax error: unclosed string literal"})
	}
	if inDouble && quoteStart >= 0 {
		out = append(out, Issue{quoteStart, quoteStart + 1, 1, "SQL syntax error: unclosed quoted identifier"})
	}

	// Strip string literals and comments for structural regex checks
	clean := maskStringLiterals(sql)

	isFullStmt := topStmtRe.MatchString(clean)
	if isFullStmt && !dynamic && len(parenStack) > 0 {
		p := parenStack[len(parenStack)-1]
		out = append(out, Issue{p, p + 1, 1, "SQL syntax error: unclosed parenthesis '('"})
	}

	if m := danglingCommaRe.FindStringIndex(clean); m != nil {
		out = append(out, Issue{m[0], m[0] + 1, 1, "SQL syntax error: dangling comma"})
	}
	if m := doubleCommaRe.FindStringIndex(clean); m != nil {
		out = append(out, Issue{m[0], m[1], 1, "SQL syntax error: consecutive commas"})
	}
	if m := leadingCommaRe.FindStringIndex(clean); m != nil {
		out = append(out, Issue{m[1] - 1, m[1], 1, "SQL syntax error: unexpected comma"})
	}
	if m := dupOpRe.FindStringIndex(clean); m != nil {
		out = append(out, Issue{m[0], m[1], 1, "SQL syntax error: consecutive logical operators"})
	}
	if isFullStmt {
		if m := emptySelectRe.FindStringIndex(clean); m != nil {
			out = append(out, Issue{m[0], m[1], 1, "SQL syntax error: empty SELECT list before FROM"})
		}
		if !dynamic {
			if m := trailingClause.FindStringSubmatchIndex(clean); m != nil {
				out = append(out, Issue{m[2], m[3], 1, fmt.Sprintf("SQL syntax error: incomplete %s clause", strings.ToUpper(clean[m[2]:m[3]]))})
			}
		}
	}

	return out
}

func maskSQLComments(sql string) string {
	b := []byte(sql)
	inSingle := false
	inDouble := false
	for i := 0; i < len(b); i++ {
		if inSingle {
			if b[i] == '\'' {
				if i+1 < len(b) && b[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if inDouble {
			if b[i] == '"' {
				if i+1 < len(b) && b[i+1] == '"' {
					i++
					continue
				}
				inDouble = false
			}
			continue
		}
		if b[i] == '\'' {
			inSingle = true
			continue
		}
		if b[i] == '"' {
			inDouble = true
			continue
		}
		// Line comment -- ...
		if b[i] == '-' && i+1 < len(b) && b[i+1] == '-' {
			for i < len(b) && b[i] != '\n' {
				b[i] = ' '
				i++
			}
			continue
		}
		// Block comment /* ... */
		if b[i] == '/' && i+1 < len(b) && b[i+1] == '*' {
			b[i], b[i+1] = ' ', ' '
			i += 2
			for i < len(b) {
				if b[i] == '*' && i+1 < len(b) && b[i+1] == '/' {
					b[i], b[i+1] = ' ', ' '
					i++
					break
				}
				if b[i] != '\n' {
					b[i] = ' '
				}
				i++
			}
		}
	}
	return string(b)
}

func parseDollarTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	if s[1] == '$' {
		return "$$", true
	}
	if !((s[1] >= 'a' && s[1] <= 'z') || (s[1] >= 'A' && s[1] <= 'Z') || s[1] == '_') {
		return "", false
	}
	for i := 2; i < len(s); i++ {
		c := s[i]
		if c == '$' {
			return s[:i+1], true
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return "", false
		}
	}
	return "", false
}

func maskStringLiterals(sql string) string {
	b := []byte(maskSQLComments(sql))
	inSingle := false
	inSingleEscape := false
	dollarTag := ""
	for i := 0; i < len(b); i++ {
		if dollarTag != "" {
			if b[i] == '$' && strings.HasPrefix(string(b[i:]), dollarTag) {
				i += len(dollarTag) - 1
				dollarTag = ""
				continue
			}
			if b[i] != '\n' {
				b[i] = ' '
			}
			continue
		}
		if inSingle {
			if inSingleEscape && b[i] == '\\' && i+1 < len(b) {
				if b[i] != '\n' {
					b[i] = ' '
				}
				if b[i+1] != '\n' {
					b[i+1] = ' '
				}
				i++
				continue
			}
			if b[i] == '\'' {
				if i+1 < len(b) && b[i+1] == '\'' {
					b[i], b[i+1] = ' ', ' '
					i++
					continue
				}
				inSingle = false
				inSingleEscape = false
				continue
			}
			if b[i] != '\n' {
				b[i] = ' '
			}
			continue
		}
		if (b[i] == 'E' || b[i] == 'e') && i+1 < len(b) && b[i+1] == '\'' && (i == 0 || !isWord(b[i-1])) {
			inSingle = true
			inSingleEscape = true
			b[i] = ' '
			i++
			continue
		}
		if b[i] == '$' {
			if tag, ok := parseDollarTag(string(b[i:])); ok {
				dollarTag = tag
				i += len(tag) - 1
				continue
			}
		}
		if b[i] == '\'' {
			inSingle = true
			inSingleEscape = false
		}
	}
	return string(b)
}

var sqlNonColumnWords = map[string]bool{}

func init() {
	words := "select distinct from where join left right inner outer full cross natural on using " +
		"and or not in is null true false as into values update set delete returning " +
		"group by order asc desc nulls first last limit offset having union all except intersect " +
		"with recursive case when then else end cast like ilike similar to between exists any some " +
		"over partition filter within without extract epoch from interval current_timestamp current_date " +
		"current_time localtimestamp default excluded conflict do nothing coalesce nullif " +
		"at time zone precision varying row rows only next ties others unbounded preceding following current respect ignore lateral ordinality " +
		"doy dow isodow isoyear year month day hour minute second week quarter century decade millennium milliseconds microseconds timezone timezone_hour timezone_minute " +
		"count sum avg min max now lower upper trim btrim ltrim rtrim length substr substring " +
		"concat replace split_part to_char to_date to_timestamp date_trunc age row_number rank dense_rank " +
		"int integer bigint smallint serial bigserial text varchar char boolean bool float double " +
		"numeric decimal real date time timestamp timestamptz uuid json jsonb bytea " +
		"for share update skip locked wait nowait fetch of no key " +
		"ctid xmin xmax cmin cmax tableoid"
	for _, w := range strings.Fields(words) {
		sqlNonColumnWords[w] = true
	}
}

var (
	identRe     = regexp.MustCompile(`[A-Za-z_]\w*`)
	asAliasRe   = regexp.MustCompile(`(?i)\bAS\s+"?([A-Za-z_]\w*)"?`)
	whereClause = regexp.MustCompile(`(?is)\b(?:WHERE|ORDER\s+BY|GROUP\s+BY|HAVING)\b`)
	selectKwRe  = regexp.MustCompile(`(?i)\bSELECT\b(?:\s+DISTINCT\b)?`)
)

func isNonColumnIdent(low string) bool {
	return sqlNonColumnWords[low] || sqlKeywords[low] || sqlFunctions[low] || sqlTypes[low]
}

func buildLocalBodyScope(body string, base Scope, cat *indexer.Catalog) (Scope, bool) {
	local := Scope{}
	clean := maskStringLiterals(body)
	hasUnknown := false
	for _, idx := range aliasRe.FindAllStringSubmatchIndex(clean, -1) {
		if isFalseAliasKeywordMatch(clean, idx[0]) {
			continue
		}
		tbl := body[idx[2]:idx[3]]
		low := strings.ToLower(indexer.StripSchema(tbl))
		if strings.HasPrefix(tbl, "__") || strings.Contains(tbl, "__") {
			hasUnknown = true
			continue
		}
		if notAlias[low] {
			continue
		}
		after := strings.TrimSpace(clean[idx[3]:])
		if strings.HasPrefix(after, "(") {
			hasUnknown = true
			continue
		}
		var t *indexer.Table
		if cat != nil {
			t = cat.Table(tbl)
		}
		if t == nil {
			t = base[low]
		}
		if t == nil {
			if isSystemTable(tbl) {
				hasUnknown = true
				continue
			}
			hasUnknown = true
			continue
		}
		local[low] = t
		if idx[4] >= 0 {
			alias := strings.ToLower(body[idx[4]:idx[5]])
			if !notAlias[alias] {
				local[alias] = t
			}
		}
	}
	return local, hasUnknown
}

func checkUnqualifiedColumns(sql string, sc Scope, cat *indexer.Catalog) []Issue {
	if strings.Contains(strings.ToUpper(maskStringLiterals(sql)), "WITH ") {
		ctes, spans, mainStart := extractCTESpans(sql, sc, cat)
		if len(spans) == 0 {
			return nil
		}
		var out []Issue
		prior := Scope{}
		for k, t := range sc {
			prior[k] = t
		}
		for _, sp := range spans {
			body := sql[sp.bodyStart:sp.bodyEnd]
			local, hasUnknown := buildLocalBodyScope(body, prior, cat)
			if !hasUnknown && len(local.Tables()) > 0 {
				out = append(out, checkQueryBodyUnqualified(body, sp.bodyStart, local)...)
			}
			if sp.tbl != nil {
				prior[strings.ToLower(sp.name)] = sp.tbl
			}
		}
		if mainStart > 0 && mainStart < len(sql) {
			mainBody := sql[mainStart:]
			mainBase := Scope{}
			for k, t := range prior {
				mainBase[k] = t
			}
			for k, t := range ctes {
				mainBase[k] = t
			}
			local, hasUnknown := buildLocalBodyScope(mainBody, mainBase, cat)
			if !hasUnknown && len(local.Tables()) > 0 {
				out = append(out, checkQueryBodyUnqualified(mainBody, mainStart, local)...)
			}
		}
		return out
	}
	return checkQueryBodyUnqualified(sql, 0, sc)
}

// findTopLevelFrom finds the index of the top-level FROM keyword after start, or -1.
func findTopLevelFrom(clean string, start int) int {
	depth := 0
	for i := start; i < len(clean); i++ {
		switch clean[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 && i+4 <= len(clean) && strings.EqualFold(clean[i:i+4], "FROM") {
				prevOK := i == 0 || !isWord(clean[i-1])
				nextOK := i+4 == len(clean) || !isWord(clean[i+4])
				if prevOK && nextOK {
					return i
				}
			}
		}
	}
	return -1
}

func checkQueryBodyUnqualified(sql string, baseOffset int, sc Scope) []Issue {
	clean := maskStringLiterals(sql)

	// Collect explicit AS aliases from SELECT so ORDER BY / GROUP BY alias isn't flagged
	aliases := map[string]bool{}
	for _, m := range asAliasRe.FindAllStringSubmatch(clean, -1) {
		aliases[strings.ToLower(m[1])] = true
	}
	// Also collect table names/aliases in scope
	tables := sc.Tables()
	hasCol := func(name string) bool {
		for _, t := range tables {
			if t.Column(name) != nil {
				return true
			}
		}
		return false
	}

	var out []Issue
	seenPos := map[int]bool{}
	scanRange := func(start, end int) {
		if start < 0 || end <= start || end > len(clean) {
			return
		}
		sub := clean[start:end]
		for _, m := range identRe.FindAllStringIndex(sub, -1) {
			absStart := start + m[0]
			absEnd := start + m[1]
			if seenPos[absStart] {
				continue
			}
			word := sub[m[0]:m[1]]
			low := strings.ToLower(word)

			if strings.HasPrefix(word, "__") || isNonColumnIdent(low) || aliases[low] || sc[low] != nil {
				continue
			}
			if absStart > 0 {
				prev := clean[absStart-1]
				if prev == '.' || prev == '$' || prev == ':' || prev == '\'' || prev == '"' {
					continue
				}
			}
			if absEnd < len(clean) {
				next := clean[absEnd]
				if next == '.' || next == '(' {
					continue
				}
			}
			if hasCol(word) {
				continue
			}
			seenPos[absStart] = true
			msg := fmt.Sprintf("Column '%s' does not exist on table(s) in scope", word)
			if len(tables) == 1 {
				if sug := closestColumn(tables[0], word); sug != "" {
					msg += fmt.Sprintf(" (did you mean '%s'?)", sug)
				}
			}
			out = append(out, Issue{baseOffset + absStart, baseOffset + absEnd, 1, msg})
		}
	}

	// 1. Check top-level SELECT list (including expressions and function arguments like json_build_object)
	if sm := selectKwRe.FindStringIndex(clean); sm != nil {
		fromIdx := findTopLevelFrom(clean, sm[1])
		if fromIdx > sm[1] {
			scanRange(sm[1], fromIdx)
		}
	}

	// 2. Check WHERE / ORDER BY / GROUP BY / HAVING tail (stop before top-level RETURNING, handled by checkDMLColumns)
	if wm := whereClause.FindStringIndex(clean); wm != nil {
		end := len(clean)
		if rm := findTopLevelKeyword(clean, wm[0], "RETURNING"); rm > wm[0] {
			end = rm
		}
		scanRange(wm[0], end)
	}
	return out
}

var (
	insertHeadRe   = regexp.MustCompile(`(?is)\bINSERT\s+(?:OR\s+\w+\s+)?INTO\s+([A-Za-z_][\w."]*)\s*(?:AS\s+[A-Za-z_]\w*\s*)?\(`)
	updateHeadRe   = regexp.MustCompile(`(?is)\bUPDATE\s+(?:ONLY\s+)?([A-Za-z_][\w."]*)(?:\s+(?:AS\s+)?([A-Za-z_]\w*))?\s+SET\b`)
	onConflictRe   = regexp.MustCompile(`(?is)\bON\s+CONFLICT\s*\(`)
	doUpdateSetRe  = regexp.MustCompile(`(?is)\bDO\s+UPDATE\s+SET\b`)
	valuesKwRe     = regexp.MustCompile(`(?is)^\s*VALUES\b`)
	dmlColIdentRe  = regexp.MustCompile(`^\s*"?([A-Za-z_]\w*)"?\s*$`)
)

func findTopLevelKeyword(clean string, start int, kw string) int {
	depth := 0
	kwLen := len(kw)
	for i := start; i+kwLen <= len(clean); i++ {
		switch clean[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 && strings.EqualFold(clean[i:i+kwLen], kw) {
				prevOK := i == 0 || !isWord(clean[i-1])
				nextOK := i+kwLen == len(clean) || !isWord(clean[i+kwLen])
				if prevOK && nextOK {
					return i
				}
			}
		}
	}
	return -1
}

type sqlSpan struct {
	text  string
	start int
}

func splitTopLevelSQLCommas(s string, base int) []sqlSpan {
	var out []sqlSpan
	depth := 0
	seg := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, sqlSpan{text: s[seg:i], start: base + seg})
				seg = i + 1
			}
		}
	}
	if seg <= len(s) {
		out = append(out, sqlSpan{text: s[seg:], start: base + seg})
	}
	return out
}

func findDMLClauseEnd(clean string, start int, stopKeywords ...string) int {
	depth := 0
	for i := start; i < len(clean); i++ {
		switch clean[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ';':
			if depth == 0 {
				return i
			}
		default:
			if depth == 0 && (i == 0 || !isWord(clean[i-1])) {
				for _, kw := range stopKeywords {
					if i+len(kw) <= len(clean) && strings.EqualFold(clean[i:i+len(kw)], kw) {
						if i+len(kw) == len(clean) || !isWord(clean[i+len(kw)]) {
							return i
						}
					}
				}
			}
		}
	}
	return len(clean)
}

func validateSetAssignments(clean string, setBodyStart, setBodyEnd int, target *indexer.Table) []Issue {
	if target == nil || setBodyEnd <= setBodyStart {
		return nil
	}
	var out []Issue
	for _, sp := range splitTopLevelSQLCommas(clean[setBodyStart:setBodyEnd], setBodyStart) {
		eq := strings.IndexByte(sp.text, '=')
		if eq <= 0 {
			continue
		}
		lhs := sp.text[:eq]
		trimmed := strings.TrimSpace(lhs)
		if trimmed == "" || strings.HasPrefix(trimmed, "(") {
			continue
		}
		// Strip optional table qualifier (rare in SET) and quotes
		if dot := strings.LastIndexByte(trimmed, '.'); dot >= 0 {
			trimmed = trimmed[dot+1:]
		}
		colName := strings.Trim(trimmed, "\"`")
		if colName == "" || strings.HasPrefix(colName, "__") || isNonColumnIdent(strings.ToLower(colName)) {
			continue
		}
		if target.Column(colName) == nil {
			idx := strings.Index(sp.text[:eq], colName)
			vStart := sp.start
			if idx >= 0 {
				vStart = sp.start + idx
			}
			msg := fmt.Sprintf("Column '%s' does not exist on table '%s'", colName, target.Name)
			if sug := closestColumn(target, colName); sug != "" {
				msg += fmt.Sprintf(" (did you mean '%s'?)", sug)
			}
			out = append(out, Issue{vStart, vStart + len(colName), 1, msg})
		}
	}
	return out
}

// checkDMLColumns validates column names and value arity in INSERT, UPDATE SET,
// ON CONFLICT (...) DO UPDATE SET, and RETURNING clauses.
func checkDMLColumns(sql string, dynamic bool, sc Scope, cat *indexer.Catalog) []Issue {
	if cat == nil || len(cat.Tables) == 0 {
		return nil
	}
	clean := maskStringLiterals(sql)
	var out []Issue
	var targetTbl *indexer.Table

	// 1. INSERT INTO <table> (<cols>) [VALUES (...)]
	if im := insertHeadRe.FindStringSubmatchIndex(clean); im != nil {
		tblName := sql[im[2]:im[3]]
		targetTbl = cat.Table(tblName)
		openParen := im[1] - 1
		closeParen := matchParen(clean, openParen)
		if targetTbl != nil && closeParen > openParen {
			colSpans := splitTopLevelSQLCommas(clean[openParen+1:closeParen], openParen+1)
			colCount := 0
			for _, sp := range colSpans {
				trimmed := strings.TrimSpace(sp.text)
				if trimmed == "" {
					continue
				}
				colCount++
				if cm := dmlColIdentRe.FindStringSubmatch(trimmed); cm != nil {
					colName := cm[1]
					if strings.HasPrefix(colName, "__") || isNonColumnIdent(strings.ToLower(colName)) {
						continue
					}
					if targetTbl.Column(colName) == nil {
						idx := strings.Index(sp.text, colName)
						vStart := sp.start
						if idx >= 0 {
							vStart = sp.start + idx
						}
						msg := fmt.Sprintf("Column '%s' does not exist on table '%s'", colName, targetTbl.Name)
						if sug := closestColumn(targetTbl, colName); sug != "" {
							msg += fmt.Sprintf(" (did you mean '%s'?)", sug)
						}
						out = append(out, Issue{vStart, vStart + len(colName), 1, msg})
					}
				}
			}

			// Check VALUES (...) tuple arity against column count when non-dynamic
			if !dynamic && colCount > 0 && closeParen+1 < len(clean) {
				afterCols := clean[closeParen+1:]
				if vm := valuesKwRe.FindStringIndex(afterCols); vm != nil {
					pos := closeParen + 1 + vm[1]
					for pos < len(clean) {
						rest := strings.TrimLeft(clean[pos:], " \t\r\n")
						pos = len(clean) - len(rest)
						if pos >= len(clean) || clean[pos] != '(' {
							break
						}
						tEnd := matchParen(clean, pos)
						if tEnd < 0 {
							break
						}
						tupleBody := clean[pos+1 : tEnd]
						if !strings.Contains(tupleBody, "__") {
							vals := splitTopLevelSQLCommas(tupleBody, pos+1)
							valCount := 0
							for _, v := range vals {
								if strings.TrimSpace(v.text) != "" {
									valCount++
								}
							}
							if valCount > 0 && valCount != colCount {
								out = append(out, Issue{
									pos, tEnd + 1, 1,
									fmt.Sprintf("INSERT specifies %d column(s) but VALUES tuple has %d value(s)", colCount, valCount),
								})
							}
						}
						pos = tEnd + 1
						afterTuple := strings.TrimLeft(clean[pos:], " \t\r\n")
						if !strings.HasPrefix(afterTuple, ",") {
							break
						}
						pos = len(clean) - len(afterTuple) + 1
					}
				}
			}
		}
	}

	// 2. UPDATE <table> [AS alias] SET col = expr, ...
	if um := updateHeadRe.FindStringSubmatchIndex(clean); um != nil {
		// Make sure this isn't "DO UPDATE SET" (handled below)
		before := strings.TrimRight(clean[:um[0]], " \t\r\n")
		if !strings.HasSuffix(strings.ToUpper(before), "DO") {
			tblName := sql[um[2]:um[3]]
			if t := cat.Table(tblName); t != nil {
				targetTbl = t
				setEnd := findDMLClauseEnd(clean, um[1], "FROM", "WHERE", "RETURNING")
				out = append(out, validateSetAssignments(clean, um[1], setEnd, t)...)
			}
		}
	}

	// 3. ON CONFLICT (<cols>) DO UPDATE SET <col> = ...
	if targetTbl != nil {
		if cm := onConflictRe.FindStringIndex(clean); cm != nil {
			openParen := cm[1] - 1
			closeParen := matchParen(clean, openParen)
			if closeParen > openParen {
				for _, sp := range splitTopLevelSQLCommas(clean[openParen+1:closeParen], openParen+1) {
					trimmed := strings.TrimSpace(sp.text)
					if trimmed == "" || strings.Contains(trimmed, "(") {
						continue
					}
					if idm := dmlColIdentRe.FindStringSubmatch(trimmed); idm != nil {
						colName := idm[1]
						if strings.HasPrefix(colName, "__") || isNonColumnIdent(strings.ToLower(colName)) {
							continue
						}
						if targetTbl.Column(colName) == nil {
							idx := strings.Index(sp.text, colName)
							vStart := sp.start
							if idx >= 0 {
								vStart = sp.start + idx
							}
							msg := fmt.Sprintf("Column '%s' does not exist on table '%s'", colName, targetTbl.Name)
							if sug := closestColumn(targetTbl, colName); sug != "" {
								msg += fmt.Sprintf(" (did you mean '%s'?)", sug)
							}
							out = append(out, Issue{vStart, vStart + len(colName), 1, msg})
						}
					}
				}
			}
		}
		if dm := doUpdateSetRe.FindStringIndex(clean); dm != nil {
			setEnd := findDMLClauseEnd(clean, dm[1], "WHERE", "RETURNING")
			out = append(out, validateSetAssignments(clean, dm[1], setEnd, targetTbl)...)
		}
	}

	// 4. RETURNING <cols>
	if retPos := findTopLevelKeyword(clean, 0, "RETURNING"); retPos >= 0 {
		retStart := retPos + len("RETURNING")
		retEnd := findDMLClauseEnd(clean, retStart)
		tables := sc.Tables()
		if targetTbl != nil && len(tables) == 0 {
			tables = []*indexer.Table{targetTbl}
		}
		if len(tables) > 0 && retEnd > retStart {
			retAliases := map[string]bool{}
			for _, m := range asAliasRe.FindAllStringSubmatch(clean[retStart:retEnd], -1) {
				retAliases[strings.ToLower(m[1])] = true
			}
			for _, m := range identRe.FindAllStringIndex(clean[retStart:retEnd], -1) {
				absStart := retStart + m[0]
				absEnd := retStart + m[1]
				word := clean[absStart:absEnd]
				low := strings.ToLower(word)
				if strings.HasPrefix(word, "__") || isNonColumnIdent(low) || retAliases[low] || sc[low] != nil {
					continue
				}
				if absStart > 0 {
					prev := clean[absStart-1]
					if prev == '.' || prev == '$' || prev == ':' || prev == '\'' || prev == '"' {
						continue
					}
				}
				if absEnd < len(clean) && (clean[absEnd] == '.' || clean[absEnd] == '(') {
					continue
				}
				found := false
				for _, t := range tables {
					if t.Column(word) != nil {
						found = true
						break
					}
				}
				if !found {
					msg := fmt.Sprintf("Column '%s' does not exist on table(s) in scope", word)
					if targetTbl != nil {
						msg = fmt.Sprintf("Column '%s' does not exist on table '%s'", word, targetTbl.Name)
						if sug := closestColumn(targetTbl, word); sug != "" {
							msg += fmt.Sprintf(" (did you mean '%s'?)", sug)
						}
					}
					out = append(out, Issue{absStart, absEnd, 1, msg})
				}
			}
		}
	}

	return out
}

