package rawsql

import (
	"go/ast"
	"go/token"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/rusmanplatd/goravel-lsp/internal/indexer"
)

// OutCol is one output column of a SELECT list (virtual offsets into Doc.Text).
type OutCol struct {
	Name      string // output name (alias or column)
	Qualifier string // table alias, if `q.col`
	SrcCol    string // source column, if a plain column reference
	Expr      string // expression text (e.g., "p.name", "COUNT(*)")
	IsAlias   bool   // true when explicitly aliased
	VStart    int    // virtual start of output name (alias if IsAlias, else column)
	VEnd      int    // virtual end of output name
	SrcVStart int    // virtual start of source column when IsAlias
	SrcVEnd   int    // virtual end of source column when IsAlias
}

// QueryCall is a facades.DB()/Orm().Query(), contracts/database/db, or database/sql call.
type QueryCall struct {
	Method       string
	FuncName     string
	FuncStart    int
	CallStart    int
	CallEnd      int
	ArgStart     int // query argument range
	ArgEnd       int
	Doc          *Doc // query with variables inlined
	DestStruct   string
	InlineStruct *indexer.StructInfo // resolved inline anonymous or file-local struct
	Cols         []OutCol
	Star         bool
	NArgs        int
	ArgsOpaque   bool // slices / spread: argument count unknown
}

type queryMethodSpec struct {
	queryIdx int
	hasDest  bool // arg 0 is scan destination (e.g. db.Select(&dest, query, args...))
}

var queryMethods = map[string]queryMethodSpec{
	"Select":          {queryIdx: 1, hasDest: true},
	"Insert":          {queryIdx: 0},
	"Update":          {queryIdx: 0},
	"Delete":          {queryIdx: 0},
	"Statement":       {queryIdx: 0},
	"Exec":            {queryIdx: 0},
	"Raw":             {queryIdx: 0},
	"Query":           {queryIdx: 0},
	"QueryRow":        {queryIdx: 0},
	"QueryContext":    {queryIdx: 1},
	"QueryRowContext": {queryIdx: 1},
	"ExecContext":     {queryIdx: 1},
}

func typeString(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return "*" + typeString(t.X)
	case *ast.SelectorExpr:
		return typeString(t.X) + "." + t.Sel.Name
	case *ast.ArrayType:
		return "[]" + typeString(t.Elt)
	case *ast.InterfaceType:
		return "any"
	}
	return ""
}

func analyzeQueries(fi *FileInfo, fd *ast.FuncDecl, fileStructs map[string]*indexer.StructInfo, cat *indexer.Catalog, off func(token.Pos) int,
	build func(ast.Expr, int, map[string][]ast.Expr) *Doc) {
	env := map[string][]ast.Expr{}
	types := map[string]string{}
	localStructs := map[string]*indexer.StructInfo{} // var name -> inline anonymous struct
	localNamedStructs := map[string]*indexer.StructInfo{}
	for k, v := range fileStructs {
		localNamedStructs[k] = v
	}

	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.TypeSpec:
			if st, ok := x.Type.(*ast.StructType); ok && x.Name != nil {
				localNamedStructs[x.Name.Name] = parseLocalStruct(x.Name.Name, st)
			}
		case *ast.AssignStmt:
			if len(x.Lhs) != 1 || len(x.Rhs) != 1 {
				return true
			}
			id, ok := x.Lhs[0].(*ast.Ident)
			if !ok {
				return true
			}
			switch x.Tok {
			case token.ADD_ASSIGN:
				env[id.Name] = append(env[id.Name], x.Rhs[0])
			case token.DEFINE, token.ASSIGN:
				env[id.Name] = []ast.Expr{x.Rhs[0]}
				rhs := x.Rhs[0]
				if u, ok := rhs.(*ast.UnaryExpr); ok && u.Op == token.AND {
					rhs = u.X
				}
				switch r := rhs.(type) {
				case *ast.CompositeLit:
					if r.Type != nil {
						types[id.Name] = typeString(r.Type)
						if st := unwrapStructType(r.Type); st != nil {
							localStructs[id.Name] = parseLocalStruct("", st)
						}
					}
				case *ast.CallExpr:
					if f, ok := r.Fun.(*ast.Ident); ok && f.Name == "make" && len(r.Args) > 0 {
						types[id.Name] = typeString(r.Args[0])
						if st := unwrapStructType(r.Args[0]); st != nil {
							localStructs[id.Name] = parseLocalStruct("", st)
						}
					}
				}
			}
		case *ast.ValueSpec:
			if x.Type != nil {
				st := unwrapStructType(x.Type)
				ts := typeString(x.Type)
				for _, n := range x.Names {
					types[n.Name] = ts
					if st != nil {
						localStructs[n.Name] = parseLocalStruct("", st)
					}
				}
			}
		}
		return true
	})
	// parameters
	if fd.Type.Params != nil {
		for _, p := range fd.Type.Params.List {
			st := unwrapStructType(p.Type)
			ts := typeString(p.Type)
			for _, n := range p.Names {
				types[n.Name] = ts
				if st != nil {
					localStructs[n.Name] = parseLocalStruct("", st)
				}
			}
		}
	}

	// Track .Raw(...).Scan(&dest) chains
	scanDestForRaw := map[*ast.CallExpr]ast.Expr{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Scan" && sel.Sel.Name != "Find" && sel.Sel.Name != "First") {
			return true
		}
		if inner, ok := sel.X.(*ast.CallExpr); ok {
			if isel, ok := inner.Fun.(*ast.SelectorExpr); ok && isel.Sel.Name == "Raw" {
				scanDestForRaw[inner] = call.Args[0]
			}
		}
		return true
	})

	fnStart := off(fd.Pos())
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		spec, ok := queryMethods[sel.Sel.Name]
		if !ok || len(call.Args) <= spec.queryIdx {
			return true
		}
		strict, recvOK := isSQLReceiver(sel.X)
		if !recvOK {
			return true
		}
		qi := spec.queryIdx
		doc := build(call.Args[qi], fnStart, env)
		if len(doc.Segs) == 0 {
			return true
		}
		// For broader receivers (tx/db/database/sql), require the query argument to look like SQL
		if !strict && !isStandaloneOrFragmentSQL(doc.Text) {
			return true
		}
		method := sel.Sel.Name
		if method == "Raw" {
			method = "Select"
		}
		qc := &QueryCall{
			Method: method, FuncName: fd.Name.Name, FuncStart: fnStart,
			CallStart: off(call.Pos()), CallEnd: off(call.End()),
			ArgStart: off(call.Args[qi].Pos()), ArgEnd: off(call.Args[qi].End()),
			Doc: doc, NArgs: len(call.Args) - qi - 1,
		}
		if call.Ellipsis.IsValid() {
			qc.ArgsOpaque = true
		}
		for _, a := range call.Args[qi+1:] {
			if id, ok := a.(*ast.Ident); ok && strings.HasPrefix(types[id.Name], "[]") {
				qc.ArgsOpaque = true
			}
		}
		var destArg ast.Expr
		if spec.hasDest {
			destArg = call.Args[0]
		} else if da, ok := scanDestForRaw[call]; ok {
			destArg = da
		}
		if method == "Select" {
			if destArg != nil {
				if u, ok := destArg.(*ast.UnaryExpr); ok && u.Op == token.AND {
					if id, ok := u.X.(*ast.Ident); ok {
						if ist := localStructs[id.Name]; ist != nil && (len(ist.Fields) > 0 || len(ist.Embeds) > 0) {
							qc.InlineStruct = resolveEmbeddedStruct(ist, localNamedStructs, cat)
						} else {
							t := strings.TrimLeft(types[id.Name], "[]*")
							if i := strings.LastIndex(t, "."); i >= 0 {
								t = t[i+1:]
							}
							if cat.Struct(t) != nil {
								qc.DestStruct = t
							} else if lst := localNamedStructs[t]; lst != nil && (len(lst.Fields) > 0 || len(lst.Embeds) > 0) {
								qc.DestStruct = t
								qc.InlineStruct = resolveEmbeddedStruct(lst, localNamedStructs, cat)
							}
						}
					}
				}
			}
			qc.Cols, qc.Star = ParseSelectList(doc.Text)
		}
		fi.Queries = append(fi.Queries, qc)
		return true
	})
}

func unwrapStructType(e ast.Expr) *ast.StructType {
	for e != nil {
		switch t := e.(type) {
		case *ast.StructType:
			return t
		case *ast.ArrayType:
			e = t.Elt
		case *ast.StarExpr:
			e = t.X
		default:
			return nil
		}
	}
	return nil
}

func parseLocalStruct(name string, st *ast.StructType) *indexer.StructInfo {
	si := &indexer.StructInfo{Name: name}
	if st == nil || st.Fields == nil {
		return si
	}
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			// Embedded struct (e.g. models.CITOrder or BaseModel)
			emb := strings.TrimLeft(typeString(f.Type), "*")
			if i := strings.LastIndex(emb, "."); i >= 0 {
				emb = emb[i+1:]
			}
			if emb != "" {
				si.Embeds = append(si.Embeds, emb)
			}
			continue
		}
		gt := typeString(f.Type)
		var tag reflect.StructTag
		if f.Tag != nil {
			if raw, err := strconv.Unquote(f.Tag.Value); err == nil {
				tag = reflect.StructTag(raw)
			}
		}
		for _, n := range f.Names {
			if !n.IsExported() {
				continue
			}
			col := ""
			var alt []string
			if dbTag := strings.TrimSpace(tag.Get("db")); dbTag != "" {
				if dbTag == "-" {
					continue
				}
				col = strings.Split(dbTag, ",")[0]
			}
			if gormTag := tag.Get("gorm"); gormTag != "" {
				for _, part := range strings.Split(gormTag, ";") {
					if strings.HasPrefix(part, "column:") {
						gc := strings.TrimPrefix(part, "column:")
						if col == "" {
							col = gc
						} else if gc != col {
							alt = append(alt, gc)
						}
					}
				}
			}
			if jsonTag := strings.TrimSpace(tag.Get("json")); jsonTag != "" && jsonTag != "-" {
				jc := strings.Split(jsonTag, ",")[0]
				if jc != "" {
					if col == "" {
						col = jc
					} else if jc != col {
						alt = append(alt, jc)
					}
				}
			}
			snake := indexer.Snake(n.Name)
			if col == "" {
				col = snake
			} else if snake != col {
				alt = append(alt, snake)
			}
			si.Fields = append(si.Fields, indexer.StructField{
				Col:    col,
				Alt:    alt,
				GoName: n.Name,
				GoType: gt,
			})
		}
	}
	return si
}

func resolveEmbeddedStruct(si *indexer.StructInfo, localNamed map[string]*indexer.StructInfo, cat *indexer.Catalog) *indexer.StructInfo {
	if si == nil || len(si.Embeds) == 0 {
		return si
	}
	cp := &indexer.StructInfo{
		Name:   si.Name,
		Fields: append([]indexer.StructField(nil), si.Fields...),
	}
	var unresolved []string
	for _, emb := range si.Embeds {
		var base *indexer.StructInfo
		if cat != nil {
			base = cat.Struct(emb)
		}
		if base == nil && localNamed != nil {
			base = localNamed[emb]
		}
		if base != nil {
			cp.Fields = append(cp.Fields, base.Fields...)
		} else {
			unresolved = append(unresolved, emb)
		}
	}
	cp.Embeds = unresolved
	return cp
}

func collectFileStructs(f *ast.File) map[string]*indexer.StructInfo {
	out := map[string]*indexer.StructInfo{}
	if f == nil {
		return out
	}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, s := range gd.Specs {
			ts, ok := s.(*ast.TypeSpec)
			if !ok || ts.Name == nil {
				continue
			}
			if st, ok := ts.Type.(*ast.StructType); ok {
				si := parseLocalStruct(ts.Name.Name, st)
				if len(si.Fields) > 0 {
					out[ts.Name.Name] = si
				}
			}
		}
	}
	return out
}

func isDBOrOrmReceiver(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if sel.Sel.Name == "DB" || sel.Sel.Name == "Query" {
		return true
	}
	return isDBOrOrmReceiver(sel.X)
}

func isSQLReceiver(e ast.Expr) (strict bool, ok bool) {
	if isDBOrOrmReceiver(e) {
		return true, true
	}
	switch x := e.(type) {
	case *ast.Ident:
		if isDBLikeIdent(x.Name) {
			return false, true
		}
	case *ast.SelectorExpr:
		if isDBLikeIdent(x.Sel.Name) {
			return false, true
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			switch sel.Sel.Name {
			case "WithContext", "Connection", "DB", "Query", "Tx", "Begin", "BeginTx":
				return false, true
			}
			return isSQLReceiver(sel.X)
		}
	}
	return false, false
}

func isDBLikeIdent(name string) bool {
	low := strings.ToLower(name)
	switch low {
	case "db", "tx", "conn", "pool", "sqldb", "sqltx", "orm", "query", "executor", "querier", "q":
		return true
	}
	return strings.HasSuffix(low, "db") || strings.HasSuffix(low, "tx") || strings.HasSuffix(low, "conn")
}

var (
	withPrefixRe = regexp.MustCompile(`(?i)^\s*WITH(?:\s+RECURSIVE)?\b`)
	selectRe     = regexp.MustCompile(`(?i)^\s*SELECT\b(\s+DISTINCT\b)?`)
	itemRe       = regexp.MustCompile(`(?is)^(?:(\w+)\.)?(\w+)(?:\s+(?:AS\s+)?"?(\w+)"?)?$`)
	asRe         = regexp.MustCompile(`(?is)\sAS\s+"?(\w+)"?$`)
	implicitAsRe = regexp.MustCompile(`(?is)\)\s+"?([A-Za-z_]\w*)"?$`)
)

// ParseSelectList extracts output columns from a top-level SELECT (including after leading WITH CTEs).
func ParseSelectList(text string) (cols []OutCol, star bool) {
	selectStart := 0
	if wt := withPrefixRe.FindStringIndex(text); wt != nil {
		// Walk past CTE definitions: WITH [RECURSIVE] name [(cols)] AS (...), ... SELECT ...
		i := wt[1]
		depth := 0
		inStr := false
		for i < len(text) {
			c := text[i]
			if inStr {
				if c == '\'' {
					if i+1 < len(text) && text[i+1] == '\'' {
						i++
					} else {
						inStr = false
					}
				}
				i++
				continue
			}
			switch c {
			case '\'':
				inStr = true
			case '(':
				depth++
			case ')':
				if depth > 0 {
					depth--
				}
			}
			if depth == 0 && (c == 'S' || c == 's') && i+6 <= len(text) && strings.EqualFold(text[i:i+6], "SELECT") &&
				(i == 0 || !isWord(text[i-1])) && (i+6 == len(text) || !isWord(text[i+6])) {
				selectStart = i
				break
			}
			i++
		}
		if selectStart == 0 {
			return nil, false
		}
	}
	selectText := text[selectStart:]
	m := selectRe.FindStringIndex(selectText)
	if m == nil {
		return nil, false
	}
	depth, start, inStr := 0, m[1], false
	var items [][2]int
	i := start
	for ; i < len(selectText); i++ {
		c := selectText[i]
		if inStr {
			if c == '\'' {
				inStr = false
			}
			continue
		}
		switch c {
		case '\'':
			inStr = true
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				items = append(items, [2]int{start, i})
				start = i + 1
			}
		}
		if depth == 0 && (c == 'F' || c == 'f') && i+4 <= len(selectText) && strings.EqualFold(selectText[i:i+4], "FROM") &&
			(i == 0 || !isWord(selectText[i-1])) && (i+4 == len(selectText) || !isWord(selectText[i+4])) {
			break
		}
	}
	items = append(items, [2]int{start, i})
	for _, it := range items {
		raw := selectText[it[0]:it[1]]
		trim := strings.TrimSpace(raw)
		lead := selectStart + it[0] + strings.Index(raw, trim)
		if trim == "" {
			continue
		}
		if trim == "*" || strings.HasSuffix(trim, ".*") {
			star = true
			continue
		}
		if mm := itemRe.FindStringSubmatchIndex(trim); mm != nil && !strings.Contains(trim, "__") {
			q, src := sub(trim, mm, 1), sub(trim, mm, 2)
			name := src
			ns, ne := mm[4], mm[5]
			isAlias := false
			srcS, srcE := 0, 0
			expr := trim
			if a := sub(trim, mm, 3); a != "" {
				name = a
				isAlias = true
				srcS, srcE = lead+mm[4], lead+mm[5]
				ns, ne = mm[6], mm[7]
				if q != "" {
					expr = q + "." + src
				} else {
					expr = src
				}
			}
			cols = append(cols, OutCol{
				Name: name, Qualifier: strings.ToLower(q), SrcCol: src,
				Expr: expr, IsAlias: isAlias,
				VStart: lead + ns, VEnd: lead + ne,
				SrcVStart: srcS, SrcVEnd: srcE,
			})
			continue
		}
		if am := asRe.FindStringSubmatchIndex(trim); am != nil {
			cols = append(cols, OutCol{
				Name: trim[am[2]:am[3]], Expr: strings.TrimSpace(trim[:am[0]]),
				IsAlias: true, VStart: lead + am[2], VEnd: lead + am[3],
			})
			continue
		}
		if im := implicitAsRe.FindStringSubmatchIndex(trim); im != nil {
			alias := trim[im[2]:im[3]]
			if !notAlias[strings.ToLower(alias)] {
				cols = append(cols, OutCol{
					Name: alias, Expr: strings.TrimSpace(trim[:im[0]+1]),
					IsAlias: true, VStart: lead + im[2], VEnd: lead + im[3],
				})
			}
		}
	}
	return cols, star
}

func sub(s string, m []int, g int) string {
	if m[2*g] < 0 {
		return ""
	}
	return s[m[2*g]:m[2*g+1]]
}

var (
	numPh    = regexp.MustCompile(`\$(\d+)`)
	strLit   = regexp.MustCompile(`'[^']*'`)
	leftJoin = regexp.MustCompile(`(?i)\b(?:LEFT|RIGHT|FULL)\s+(?:OUTER\s+)?JOIN\s+[\w."]+\s+(?:AS\s+)?([A-Za-z_]\w*)`)
)

// Placeholders returns the number of arguments the query expects, or -1 if unknown.
func (q *QueryCall) Placeholders() int {
	if q.Doc.Dynamic || isDDL(q.Doc.Text) {
		return -1
	}
	t := maskStringLiterals(q.Doc.Text)
	max := 0
	for _, m := range numPh.FindAllStringSubmatch(t, -1) {
		n := 0
		for _, ch := range m[1] {
			n = n*10 + int(ch-'0')
		}
		if n > max {
			max = n
		}
	}
	if max > 0 {
		return max
	}
	return strings.Count(t, "?")
}

// NullableAliases returns aliases introduced by outer joins.
func (q *QueryCall) NullableAliases() map[string]bool {
	out := map[string]bool{}
	for _, m := range leftJoin.FindAllStringSubmatch(q.Doc.Text, -1) {
		out[strings.ToLower(m[1])] = true
	}
	return out
}
