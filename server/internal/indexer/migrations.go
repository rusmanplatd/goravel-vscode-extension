package indexer

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	createRe       = regexp.MustCompile("(?is)CREATE\\s+TABLE\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?(?:`\\s*\\+\\s*(\\w+)\\s*\\+\\s*`|([\\w.\"]+))\\s*\\(")
	alterTableRe   = regexp.MustCompile("(?is)\\bALTER\\s+TABLE\\s+(?:IF\\s+EXISTS\\s+)?(?:`\\s*\\+\\s*(\\w+)\\s*\\+\\s*`|([\\w.\"]+))\\s+")
	alterAddClRe   = regexp.MustCompile(`(?is)^ADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?"?(\w+)"?\s+([A-Za-z_]+(?:\s*\([^)]*\))?(?:\s+(?:WITH|WITHOUT)\s+TIME\s+ZONE)?.*)`)
	alterDropClRe  = regexp.MustCompile(`(?is)^DROP\s+(?:COLUMN\s+)?(?:IF\s+EXISTS\s+)?"?(\w+)"?`)
	alterRenClRe   = regexp.MustCompile(`(?is)^RENAME\s+(?:COLUMN\s+)?"?(\w+)"?\s+TO\s+"?(\w+)"?`)
	varRe          = regexp.MustCompile(`(\w+)\s*:=\s*\(?models\.(\w+)\{\}\)?\.TableName`)
	colRe          = regexp.MustCompile(`^\s*"?(\w+)"?\s+([A-Za-z_]+(?:\s*\([^)]*\))?(?:\s+(?:WITH|WITHOUT)\s+TIME\s+ZONE)?)`)
	fkRe           = regexp.MustCompile("(?i)FOREIGN\\s+KEY\\s*\\(\\s*\"?(\\w+)\"?\\s*\\)\\s*REFERENCES\\s+(?:`\\s*\\+\\s*(\\w+)\\s*\\+\\s*`|([\\w.\"]+))\\s*\\(\\s*\"?(\\w+)\"?\\s*\\)")
	inlineRefRe    = regexp.MustCompile("(?i)REFERENCES\\s+(?:`\\s*\\+\\s*(\\w+)\\s*\\+\\s*`|([\\w.\"]+))\\s*\\(\\s*\"?(\\w+)\"?\\s*\\)")
	schemaCreateRe = regexp.MustCompile(`(?s)Schema\(\)\.(?:Connection\([^)]*\)\.)?(Create|Table)\(\s*(?:"([^"]+)"|(\w+))\s*,\s*func\s*\(\s*(\w+)\s+[^)]+\)\s*\{`)
	bpColRe        = regexp.MustCompile(`\b[A-Za-z_]\w*\.(ID|BigIncrements|Increments|Uuid|Ulid|String|Char|Text|MediumText|LongText|Integer|TinyInteger|SmallInteger|MediumInteger|BigInteger|UnsignedInteger|UnsignedBigInteger|Boolean|Decimal|Float|Double|Date|DateTime|DateTimeTz|Time|TimeTz|Timestamp|TimestampTz|Timestamps|TimestampsTz|SoftDeletes|SoftDeletesTz|Json|Jsonb|Binary|Enum|Morphs|NullableMorphs|UuidMorphs|ForeignId|ForeignUuid|ForeignUlid)\s*\(\s*(?:"([^"]+)")?`)
	bpDropColRe    = regexp.MustCompile(`\b[A-Za-z_]\w*\.DropColumn\(\s*([^)]+)\)`)
	bpRenameColRe  = regexp.MustCompile(`\b[A-Za-z_]\w*\.RenameColumn\(\s*"([^"]+)"\s*,\s*"([^"]+)"\s*\)`)
	bpFkRe         = regexp.MustCompile(`\b[A-Za-z_]\w*\.Foreign\(\s*"([^"]+)"\s*\)\.References\(\s*"([^"]+)"\s*\)\.On\(\s*"([^"]+)"\s*\)`)
	bpIdxRe        = regexp.MustCompile(`\b[A-Za-z_]\w*\.(Index|Unique|Primary)\(\s*([^)]+)\)`)
	createIdxRe    = regexp.MustCompile("(?is)CREATE\\s+(UNIQUE\\s+)?INDEX\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?[\\w.\"]+\\s+ON\\s+(?:`\\s*\\+\\s*(\\w+)\\s*\\+\\s*`|([\\w.\"]+))\\s*\\(([^)]+)\\)")
	migSigRe       = regexp.MustCompile(`Signature\(\)\s*string\s*\{\s*return\s+"([^"]+)"`)
	quotedStrRe    = regexp.MustCompile(`"([^"]+)"`)
	skipWord       = map[string]bool{"constraint": true, "primary": true, "unique": true, "foreign": true, "check": true, "index": true, "key": true, "like": true, "exclude": true}
)

func indexMigrations(c *Catalog, root string) {
	indexMigrationsWithWorkspace(c, root, FindWorkspace(root))
}

func indexMigrationsWithWorkspace(c *Catalog, root string, ws *Workspace) {
	dbDir := filepath.Join(root, "database")
	var migPaths []string
	_ = filepath.WalkDir(dbDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(dbDir, p)
		relSlash := filepath.ToSlash(rel)
		if !strings.HasPrefix(relSlash, "migrations") {
			return nil
		}
		migPaths = append(migPaths, p)
		return nil
	})
	sort.Strings(migPaths)

	// Collect imported local workspace packages referenced by migrations (e.g. shared schema helpers)
	var importedDirs []string
	seenImp := map[string]bool{}
	sources := make([]string, len(migPaths))
	for i, p := range migPaths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		sources[i] = string(data)
		for _, dir := range extractLocalImportDirs(ws, p, sources[i]) {
			if !seenImp[dir] {
				seenImp[dir] = true
				importedDirs = append(importedDirs, dir)
			}
		}
	}
	if len(importedDirs) > 0 {
		ws.IndexImportedDirs(c, importedDirs, 3)
	}

	for i, p := range migPaths {
		src := sources[i]
		if src == "" {
			continue
		}
		rel, _ := filepath.Rel(dbDir, p)
		relSlash := filepath.ToSlash(rel)
		folder := strings.Split(relSlash, "/")[0]
		tname := parseMigration(c, p, src)
		name := strings.TrimSuffix(filepath.Base(p), ".go")
		sig := name
		if sm := migSigRe.FindStringSubmatch(src); len(sm) >= 2 && sm[1] != "" {
			sig = sm[1]
		}
		c.Migrations = append(c.Migrations, &MigrationItem{
			Name:      name,
			Signature: sig,
			Folder:    folder,
			Table:     tname,
			Loc:       Location{File: p, Line: 0, Col: 0},
		})
	}
}

func parseMigration(c *Catalog, path, src string) string {
	firstTable := parseMigrationCreateOnly(c, path, src)
	if ft := parseMigrationAlterAndIndex(c, path, src); firstTable == "" {
		firstTable = ft
	}
	return firstTable
}

func extractMigrationVars(c *Catalog, src string) map[string]string {
	vars := map[string]string{} // go var -> table name
	for _, m := range varRe.FindAllStringSubmatch(src, -1) {
		if t := c.Models[m[2]]; t != nil {
			vars[m[1]] = t.Name
		} else {
			vars[m[1]] = Snake(m[2]) + "s"
		}
	}
	return vars
}

func parseMigrationCreateOnly(c *Catalog, path, src string) string {
	vars := extractMigrationVars(c, src)
	firstTable := ""

	// 1. Raw SQL CREATE TABLE
	for _, m := range createRe.FindAllStringSubmatchIndex(src, -1) {
		var tname string
		if m[2] >= 0 {
			tname = vars[src[m[2]:m[3]]]
		} else {
			tname = src[m[4]:m[5]]
		}
		if tname == "" {
			continue
		}
		open := m[1] - 1
		end := matchParen(src, open)
		if end < 0 {
			continue
		}
		t := c.ensure(tname)
		if firstTable == "" {
			firstTable = t.Name
		}
		t.MigLoc = offsetLoc(path, src, m[0])
		bodyStart := open + 1
		off := bodyStart
		for _, line := range strings.Split(src[bodyStart:end], "\n") {
			lineOff := off
			off += len(line) + 1
			if fkm := fkRe.FindStringSubmatch(line); fkm != nil {
				colName := fkm[1]
				targetTbl := fkm[3]
				if fkm[2] != "" {
					targetTbl = vars[fkm[2]]
				}
				targetTbl = StripSchema(targetTbl)
				refCol := fkm[4]
				if targetTbl != "" {
					if col := t.Column(colName); col != nil {
						col.ForeignKey = targetTbl + "." + refCol
					}
					t.addRelation(&Relation{
						TargetTable: targetTbl,
						ForeignKey:  colName,
						References:  refCol,
						Loc:         offsetLoc(path, src, lineOff),
					})
				}
				continue
			}
			mm := colRe.FindStringSubmatchIndex(line)
			if mm == nil {
				continue
			}
			name := line[mm[2]:mm[3]]
			if skipWord[strings.ToLower(name)] {
				continue
			}
			typ := strings.TrimSpace(line[mm[4]:mm[5]])
			up := strings.ToUpper(line)
			fkTarget := ""
			if irm := inlineRefRe.FindStringSubmatch(line); irm != nil {
				targetTbl := irm[2]
				if irm[1] != "" {
					targetTbl = vars[irm[1]]
				}
				targetTbl = StripSchema(targetTbl)
				if targetTbl != "" {
					fkTarget = targetTbl + "." + irm[3]
					t.addRelation(&Relation{
						TargetTable: targetTbl,
						ForeignKey:  name,
						References:  irm[3],
						Loc:         offsetLoc(path, src, lineOff+mm[2]),
					})
				}
			}
			t.add(&Column{
				Name:       name,
				GoName:     "",
				SQLType:    strings.ToUpper(typ),
				Nullable:   !strings.Contains(up, "NOT NULL") && !strings.Contains(up, "PRIMARY KEY"),
				ForeignKey: fkTarget,
				MigLoc:     offsetLoc(path, src, lineOff+mm[2]),
			})
		}
	}

	return firstTable
}

func parseMigrationAlterAndIndex(c *Catalog, path, src string) string {
	vars := extractMigrationVars(c, src)
	firstTable := ""

	// 1b. Raw SQL ALTER TABLE ADD / DROP / RENAME COLUMN (supports multi-clause comma-separated actions)
	upOnly := src
	if downIdx := strings.Index(src, "Down() error"); downIdx > 0 {
		upOnly = src[:downIdx]
	}
	for _, m := range alterTableRe.FindAllStringSubmatchIndex(upOnly, -1) {
		var tname string
		if m[2] >= 0 {
			tname = vars[upOnly[m[2]:m[3]]]
		} else if m[4] >= 0 {
			tname = upOnly[m[4]:m[5]]
		}
		if tname == "" {
			continue
		}
		bodyStart := m[1]
		bodyEnd := findAlterStmtEnd(upOnly, bodyStart)
		if bodyEnd <= bodyStart {
			continue
		}
		for _, cl := range splitTopLevelCommas(upOnly[bodyStart:bodyEnd], bodyStart) {
			trimmed := strings.TrimSpace(cl.text)
			if trimmed == "" {
				continue
			}
			leadOffset := cl.start + strings.Index(cl.text, trimmed)
			if am := alterAddClRe.FindStringSubmatchIndex(trimmed); am != nil {
				colName := trimmed[am[2]:am[3]]
				if skipWord[strings.ToLower(colName)] {
					continue
				}
				rawDef := strings.TrimSpace(trimmed[am[4]:am[5]])
				fields := strings.Fields(rawDef)
				if len(fields) == 0 {
					continue
				}
				typ := fields[0]
				t := c.ensure(tname)
				if firstTable == "" {
					firstTable = t.Name
				}
				upDef := strings.ToUpper(rawDef)
				fkTarget := ""
				if irm := inlineRefRe.FindStringSubmatch(rawDef); irm != nil {
					targetTbl := irm[2]
					if irm[1] != "" {
						targetTbl = vars[irm[1]]
					}
					targetTbl = StripSchema(targetTbl)
					if targetTbl != "" {
						fkTarget = targetTbl + "." + irm[3]
						t.addRelation(&Relation{
							TargetTable: targetTbl,
							ForeignKey:  colName,
							References:  irm[3],
							Loc:         offsetLoc(path, src, leadOffset+am[2]),
						})
					}
				}
				t.add(&Column{
					Name:       colName,
					SQLType:    strings.ToUpper(typ),
					Nullable:   !strings.Contains(upDef, "NOT NULL"),
					ForeignKey: fkTarget,
					MigLoc:     offsetLoc(path, src, leadOffset+am[2]),
				})
				continue
			}
			if dm := alterDropClRe.FindStringSubmatch(trimmed); dm != nil {
				if skipWord[strings.ToLower(dm[1])] {
					continue
				}
				c.ensure(tname).removeColumn(dm[1])
				continue
			}
			if rm := alterRenClRe.FindStringSubmatch(trimmed); rm != nil {
				if skipWord[strings.ToLower(rm[1])] {
					continue
				}
				c.ensure(tname).renameColumn(rm[1], rm[2])
			}
		}
	}

	// 2. facades.Schema().Create(...) and facades.Schema().Table(...) Blueprints
	for _, m := range schemaCreateRe.FindAllStringSubmatchIndex(upOnly, -1) {
		op := upOnly[m[2]:m[3]]
		var tname string
		if m[4] >= 0 {
			tname = upOnly[m[4]:m[5]]
		} else if m[6] >= 0 {
			v := upOnly[m[6]:m[7]]
			tname = vars[v]
		}
		if tname == "" {
			continue
		}
		openBrace := m[1] - 1
		endBrace := matchBrace(upOnly, openBrace)
		if endBrace < 0 {
			continue
		}
		t := c.ensure(tname)
		if firstTable == "" {
			firstTable = t.Name
		}
		if op == "Create" || !t.MigLoc.Valid() {
			t.MigLoc = offsetLoc(path, src, m[0])
		}
		bodyStart := openBrace + 1
		off := bodyStart
		for _, line := range strings.Split(upOnly[bodyStart:endBrace], "\n") {
			lineOff := off
			off += len(line) + 1
			if dm := bpDropColRe.FindStringSubmatch(line); dm != nil {
				for _, q := range quotedStrRe.FindAllStringSubmatch(dm[1], -1) {
					t.removeColumn(q[1])
				}
				continue
			}
			if rm := bpRenameColRe.FindStringSubmatch(line); rm != nil {
				t.renameColumn(rm[1], rm[2])
				continue
			}
			if fkm := bpFkRe.FindStringSubmatch(line); fkm != nil {
				targetTbl := StripSchema(fkm[3])
				if col := t.Column(fkm[1]); col != nil {
					col.ForeignKey = targetTbl + "." + fkm[2]
				}
				t.addRelation(&Relation{
					TargetTable: targetTbl,
					ForeignKey:  fkm[1],
					References:  fkm[2],
					Loc:         offsetLoc(path, src, lineOff),
				})
				continue
			}
			if im := bpIdxRe.FindStringSubmatch(line); im != nil {
				var cols []string
				for _, q := range quotedStrRe.FindAllStringSubmatch(im[2], -1) {
					cols = append(cols, q[1])
				}
				if len(cols) > 0 {
					t.Indexes = append(t.Indexes, IndexItem{
						Columns: cols,
						Unique:  im[1] == "Unique" || im[1] == "Primary",
						Loc:     offsetLoc(path, src, lineOff),
					})
				}
				continue
			}
			cm := bpColRe.FindStringSubmatchIndex(line)
			if cm == nil {
				continue
			}
			method := line[cm[2]:cm[3]]
			colName := ""
			if cm[4] >= 0 {
				colName = line[cm[4]:cm[5]]
			}
			nullable := strings.Contains(line, ".Nullable()")
			loc := offsetLoc(path, src, lineOff+cm[0])
			switch method {
			case "ID", "BigIncrements", "Increments":
				if colName == "" {
					colName = "id"
				}
				t.add(&Column{Name: colName, SQLType: "BIGINT", Nullable: false, MigLoc: loc})
			case "Timestamps", "TimestampsTz":
				t.add(&Column{Name: "created_at", SQLType: "TIMESTAMP", Nullable: true, MigLoc: loc})
				t.add(&Column{Name: "updated_at", SQLType: "TIMESTAMP", Nullable: true, MigLoc: loc})
			case "SoftDeletes", "SoftDeletesTz":
				if colName == "" {
					colName = "deleted_at"
				}
				t.add(&Column{Name: colName, SQLType: "TIMESTAMP", Nullable: true, MigLoc: loc})
			case "Morphs", "NullableMorphs", "UuidMorphs":
				if colName != "" {
					n := strings.HasPrefix(method, "Nullable")
					t.add(&Column{Name: colName + "_id", SQLType: "VARCHAR(255)", Nullable: n, MigLoc: loc})
					t.add(&Column{Name: colName + "_type", SQLType: "VARCHAR(255)", Nullable: n, MigLoc: loc})
				}
			default:
				if colName != "" {
					t.add(&Column{
						Name:     colName,
						SQLType:  blueprintSQLType(method),
						Nullable: nullable,
						MigLoc:   loc,
					})
				}
			}
		}
	}

	// 3. Raw SQL CREATE [UNIQUE] INDEX
	for _, m := range createIdxRe.FindAllStringSubmatchIndex(src, -1) {
		unique := m[2] >= 0
		var tname string
		if m[4] >= 0 {
			tname = vars[src[m[4]:m[5]]]
		} else if m[6] >= 0 {
			tname = src[m[6]:m[7]]
		}
		if tname == "" || m[8] < 0 {
			continue
		}
		var cols []string
		for _, part := range strings.Split(src[m[8]:m[9]], ",") {
			col := strings.TrimSpace(part)
			if sp := strings.Fields(col); len(sp) > 0 {
				col = strings.Trim(sp[0], "\"`")
			}
			if col != "" {
				cols = append(cols, col)
			}
		}
		if len(cols) > 0 {
			t := c.ensure(tname)
			t.Indexes = append(t.Indexes, IndexItem{
				Columns: cols,
				Unique:  unique,
				Loc:     offsetLoc(path, src, m[0]),
			})
		}
	}

	return firstTable
}

func blueprintSQLType(method string) string {
	switch method {
	case "Uuid", "ForeignUuid":
		return "UUID"
	case "Ulid", "ForeignUlid":
		return "CHAR(26)"
	case "String":
		return "VARCHAR(255)"
	case "Char":
		return "CHAR"
	case "Text", "MediumText", "LongText":
		return "TEXT"
	case "Integer", "MediumInteger", "UnsignedInteger":
		return "INTEGER"
	case "TinyInteger", "SmallInteger":
		return "SMALLINT"
	case "BigInteger", "UnsignedBigInteger", "ForeignId":
		return "BIGINT"
	case "Boolean":
		return "BOOLEAN"
	case "Decimal":
		return "DECIMAL"
	case "Float", "Double":
		return "DOUBLE PRECISION"
	case "Date":
		return "DATE"
	case "DateTime", "DateTimeTz", "Timestamp", "TimestampTz":
		return "TIMESTAMP"
	case "Time", "TimeTz":
		return "TIME"
	case "Json":
		return "JSON"
	case "Jsonb":
		return "JSONB"
	case "Binary":
		return "BYTEA"
	default:
		return "VARCHAR(255)"
	}
}

func matchParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func matchBrace(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func offsetLoc(path, src string, off int) Location {
	line := strings.Count(src[:off], "\n")
	col := off - (strings.LastIndex(src[:off], "\n") + 1)
	return Location{File: path, Line: line, Col: col}
}

type alterClause struct {
	text  string
	start int
}

// findAlterStmtEnd finds the end of an ALTER TABLE statement body starting at start,
// stopping at a top-level semicolon, a closing backtick of a Go raw string literal,
// or the start of another top-level DDL statement when semicolons are omitted.
func findAlterStmtEnd(src string, start int) int {
	depth := 0
	inSingle := false
	for i := start; i < len(src); i++ {
		c := src[i]
		if inSingle {
			if c == '\'' {
				if i+1 < len(src) && src[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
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
		case '`':
			if depth == 0 {
				return i
			}
		}
	}
	return len(src)
}

func splitTopLevelCommas(body string, baseOffset int) []alterClause {
	var out []alterClause
	depth := 0
	inSingle := false
	segStart := 0
	for i := 0; i < len(body); i++ {
		c := body[i]
		if inSingle {
			if c == '\'' {
				if i+1 < len(body) && body[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if c == '-' && i+1 < len(body) && body[i+1] == '-' {
			for i < len(body) && body[i] != '\n' {
				i++
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, alterClause{text: body[segStart:i], start: baseOffset + segStart})
				segStart = i + 1
			}
		}
	}
	if segStart < len(body) {
		out = append(out, alterClause{text: body[segStart:], start: baseOffset + segStart})
	}
	return out
}
