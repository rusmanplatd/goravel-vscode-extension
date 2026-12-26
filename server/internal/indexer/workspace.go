package indexer

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Workspace maps local Go module paths (from go.work and go.mod replace directives)
// to their directories on disk without shelling out to `go list`.
type Workspace struct {
	WorkRoot         string            // directory containing go.work, or "" if none
	Modules          map[string]string // module import path -> absolute directory on disk
	ModuleDirs       []string          // ordered list of absolute module dirs from go.work
	pkgMu            sync.RWMutex
	pkgCache         map[string]*cachedPkg
	consumerOnce     sync.Once
	consumerModules  map[string][]string // imported pkgDir -> consumer workspace module dirs
	consumerCatMu    sync.Mutex
	consumerCatCache map[string]*Catalog // consumer modDir -> cached schema-only Catalog
}

type cachedPkg struct {
	dir        string
	files      []*parsedFile
	ddlSources []pkgDDLSource
	imports    []string // resolved local package directories
}

type pkgDDLSource struct {
	path string
	src  string
}

// FindWorkspace discovers local Go modules from the nearest enclosing go.work
// (if any) and from root/go.mod (including local replace directives).
func FindWorkspace(root string) *Workspace {
	w := &Workspace{
		Modules:  map[string]string{},
		pkgCache: map[string]*cachedPkg{},
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return w
	}

	// Walk upward to locate go.work
	if workDir := findEnclosingGoWork(absRoot); workDir != "" {
		w.WorkRoot = workDir
		for _, relDir := range parseGoWorkUses(filepath.Join(workDir, "go.work")) {
			modDir := filepath.Clean(filepath.Join(workDir, relDir))
			if st, err := os.Stat(modDir); err == nil && st.IsDir() {
				w.ModuleDirs = append(w.ModuleDirs, modDir)
				w.loadGoMod(modDir)
			}
		}
	}

	// Always load root's own go.mod (covers standalone modules and local replace directives)
	w.loadGoMod(absRoot)
	return w
}

// IsGoWorkRoot reports whether root has a go.work file directly inside it and
// does not itself look like a single Goravel app (no root database/migrations or app/models).
// When true, it returns the absolute directories of all local modules listed in go.work.
func IsGoWorkRoot(root string) ([]string, bool) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, false
	}
	workFile := filepath.Join(absRoot, "go.work")
	if st, err := os.Stat(workFile); err != nil || st.IsDir() {
		return nil, false
	}
	if dirExists(filepath.Join(absRoot, "database", "migrations")) || dirExists(filepath.Join(absRoot, "app", "models")) {
		return nil, false
	}
	var dirs []string
	for _, relDir := range parseGoWorkUses(workFile) {
		modDir := filepath.Clean(filepath.Join(absRoot, relDir))
		if dirExists(modDir) {
			dirs = append(dirs, modDir)
		}
	}
	if len(dirs) == 0 {
		return nil, false
	}
	return dirs, true
}

// ResolveImport maps a Go import path to an existing local directory on disk
// using the longest matching module prefix in w.Modules.
func (w *Workspace) ResolveImport(importPath string) (string, bool) {
	if w == nil || len(w.Modules) == 0 || importPath == "" {
		return "", false
	}
	bestMod := ""
	bestDir := ""
	for modPath, modDir := range w.Modules {
		if importPath == modPath || strings.HasPrefix(importPath, modPath+"/") {
			if len(modPath) > len(bestMod) {
				bestMod = modPath
				bestDir = modDir
			}
		}
	}
	if bestMod == "" {
		return "", false
	}
	rel := strings.TrimPrefix(importPath, bestMod)
	rel = strings.TrimPrefix(rel, "/")
	target := bestDir
	if rel != "" {
		target = filepath.Join(bestDir, filepath.FromSlash(rel))
	}
	if dirExists(target) {
		return filepath.Clean(target), true
	}
	return "", false
}

func (w *Workspace) loadGoMod(modDir string) {
	goModPath := filepath.Join(modDir, "go.mod")
	data, err := os.ReadFile(goModPath)
	if err != nil {
		return
	}
	modPath, replaces := parseGoMod(string(data))
	if modPath != "" {
		if _, exists := w.Modules[modPath]; !exists {
			w.Modules[modPath] = filepath.Clean(modDir)
		}
	}
	for oldPath, target := range replaces {
		if !isLocalReplaceTarget(target) {
			continue
		}
		absTarget := target
		if !filepath.IsAbs(absTarget) {
			absTarget = filepath.Clean(filepath.Join(modDir, target))
		}
		if dirExists(absTarget) {
			w.Modules[oldPath] = absTarget
		}
	}
}

func findEnclosingGoWork(startDir string) string {
	dir := filepath.Clean(startDir)
	for {
		if st, err := os.Stat(filepath.Join(dir, "go.work")); err == nil && !st.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func parseGoWorkUses(goWorkPath string) []string {
	data, err := os.ReadFile(goWorkPath)
	if err != nil {
		return nil
	}
	var dirs []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.Trim(strings.TrimSpace(s), "\"")
		if s != "" && !seen[s] {
			seen[s] = true
			dirs = append(dirs, s)
		}
	}
	inUseBlock := false
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := stripGoModComment(rawLine)
		if line == "" {
			continue
		}
		if inUseBlock {
			if strings.HasPrefix(line, ")") {
				inUseBlock = false
				continue
			}
			fields := strings.Fields(line)
			if len(fields) > 0 {
				add(fields[0])
			}
			continue
		}
		if strings.HasPrefix(line, "use") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "use"))
			if rest == "(" {
				inUseBlock = true
				continue
			}
			if strings.HasPrefix(rest, "(") {
				inUseBlock = true
				inner := strings.TrimSpace(strings.TrimPrefix(rest, "("))
				if strings.HasSuffix(inner, ")") {
					inner = strings.TrimSpace(strings.TrimSuffix(inner, ")"))
					inUseBlock = false
				}
				if inner != "" {
					add(inner)
				}
				continue
			}
			if rest != "" {
				add(rest)
			}
		}
	}
	sort.Strings(dirs)
	return dirs
}

func parseGoMod(src string) (modPath string, replaces map[string]string) {
	replaces = map[string]string{}
	inReplaceBlock := false
	parseReplaceLine := func(line string) {
		idx := strings.Index(line, "=>")
		if idx < 0 {
			return
		}
		lhs := strings.Fields(strings.TrimSpace(line[:idx]))
		rhs := strings.Fields(strings.TrimSpace(line[idx+2:]))
		if len(lhs) == 0 || len(rhs) == 0 {
			return
		}
		replaces[strings.Trim(lhs[0], "\"")] = strings.Trim(rhs[0], "\"")
	}
	for _, rawLine := range strings.Split(src, "\n") {
		line := stripGoModComment(rawLine)
		if line == "" {
			continue
		}
		if inReplaceBlock {
			if strings.HasPrefix(line, ")") {
				inReplaceBlock = false
				continue
			}
			parseReplaceLine(line)
			continue
		}
		if strings.HasPrefix(line, "module ") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				modPath = strings.Trim(fields[1], "\"")
			}
			continue
		}
		if strings.HasPrefix(line, "replace") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "replace"))
			if rest == "(" {
				inReplaceBlock = true
				continue
			}
			if strings.HasPrefix(rest, "(") {
				inReplaceBlock = true
				inner := strings.TrimSpace(strings.TrimPrefix(rest, "("))
				if strings.HasSuffix(inner, ")") {
					inner = strings.TrimSpace(strings.TrimSuffix(inner, ")"))
					inReplaceBlock = false
				}
				if inner != "" {
					parseReplaceLine(inner)
				}
				continue
			}
			parseReplaceLine(rest)
		}
	}
	return modPath, replaces
}

func stripGoModComment(line string) string {
	if i := strings.Index(line, "//"); i >= 0 {
		line = line[:i]
	}
	return strings.TrimSpace(line)
}

func isLocalReplaceTarget(target string) bool {
	return strings.HasPrefix(target, "./") ||
		strings.HasPrefix(target, "../") ||
		strings.HasPrefix(target, "/") ||
		target == "." ||
		target == ".."
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// HasMigrationsDir reports whether root contains a database/migrations* directory.
func HasMigrationsDir(root string) bool {
	dbDir := filepath.Join(root, "database")
	entries, err := os.ReadDir(dbDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "migrations") {
			return true
		}
	}
	return false
}

// loadPkg parses non-test .go files directly inside dir (non-recursively),
// extracts non-Down DDL sources, and resolves local workspace imports.
// Results are cached by cleaned directory path on the Workspace.
func (w *Workspace) loadPkg(dir string) *cachedPkg {
	cleanDir := filepath.Clean(dir)
	w.pkgMu.RLock()
	if cp, ok := w.pkgCache[cleanDir]; ok {
		w.pkgMu.RUnlock()
		return cp
	}
	w.pkgMu.RUnlock()

	entries, err := os.ReadDir(cleanDir)
	if err != nil {
		return nil
	}
	var goNames []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			goNames = append(goNames, name)
		}
	}
	sort.Strings(goNames)

	cp := &cachedPkg{dir: cleanDir}
	seenImp := map[string]bool{}
	addImportDir := func(d string) {
		cd := filepath.Clean(d)
		if cd != cleanDir && !seenImp[cd] {
			seenImp[cd] = true
			cp.imports = append(cp.imports, cd)
		}
	}

	for _, name := range goNames {
		p := filepath.Join(cleanDir, name)
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, p, data, parser.ParseComments)
		if err != nil || f == nil {
			continue
		}
		cp.files = append(cp.files, &parsedFile{path: p, fset: fset, file: f})

		// Collect local workspace imports
		for _, imp := range f.Imports {
			if imp.Path == nil {
				continue
			}
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if targetDir, ok := w.ResolveImport(impPath); ok {
				addImportDir(targetDir)
			}
		}

		// Collect DDL sources with *Down* function bodies blanked out
		srcStr := string(data)
		if strings.Contains(strings.ToUpper(srcStr), "CREATE") || strings.Contains(strings.ToUpper(srcStr), "ALTER") {
			filtered := maskDownFunctions(fset, f, srcStr)
			cp.ddlSources = append(cp.ddlSources, pkgDDLSource{path: p, src: filtered})
		}
	}

	// Also include a conventional models/ subdirectory inside a shared package if present
	modelsSub := filepath.Join(cleanDir, "models")
	if dirExists(modelsSub) {
		addImportDir(modelsSub)
	}

	w.pkgMu.Lock()
	w.pkgCache[cleanDir] = cp
	w.pkgMu.Unlock()
	return cp
}

// IndexImportedDirs indexes DDL and models from the given local package directories
// and their transitive local imports (bounded by maxDepth with cycle detection).
func (w *Workspace) IndexImportedDirs(c *Catalog, startDirs []string, maxDepth int) {
	if w == nil || len(startDirs) == 0 {
		return
	}
	if maxDepth <= 0 {
		maxDepth = 3
	}
	type item struct {
		dir   string
		depth int
	}
	visited := map[string]bool{}
	var ordered []*cachedPkg
	queue := make([]item, 0, len(startDirs))
	for _, d := range startDirs {
		cd := filepath.Clean(d)
		if !visited[cd] {
			visited[cd] = true
			queue = append(queue, item{dir: cd, depth: 0})
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		cp := w.loadPkg(cur.dir)
		if cp == nil {
			continue
		}
		ordered = append(ordered, cp)
		if cur.depth >= maxDepth {
			continue
		}
		for _, next := range cp.imports {
			if !visited[next] {
				visited[next] = true
				queue = append(queue, item{dir: next, depth: cur.depth + 1})
			}
		}
	}

	// Pass 1: Models & structs
	for _, cp := range ordered {
		indexModelsFromFiles(c, cp.files)
	}
	// Pass 2: CREATE TABLE first across all packages, then ALTER TABLE & indexes
	for _, cp := range ordered {
		for _, ds := range cp.ddlSources {
			parseMigrationCreateOnly(c, ds.path, ds.src)
		}
	}
	for _, cp := range ordered {
		for _, ds := range cp.ddlSources {
			parseMigrationAlterAndIndex(c, ds.path, ds.src)
		}
	}
}

// BuildForPackage builds an isolated Catalog for a single Go package directory
// inside a library module (indexing the package itself, its transitive local
// workspace imports, and any consumer workspace modules whose database/migrations*
// import this package so base tables defined in consumer services are visible).
func (w *Workspace) BuildForPackage(pkgDir string, base *Catalog) *Catalog {
	c := NewCatalog()
	c.mu.Lock()
	defer c.mu.Unlock()
	cleanPkg := filepath.Clean(pkgDir)
	c.Root = cleanPkg
	if base != nil {
		c.Configs = base.Configs
		c.EnvVars = base.EnvVars
		c.Routes = base.Routes
		c.Rules = base.Rules
	}
	w.IndexImportedDirs(c, []string{cleanPkg}, 3)
	for _, modDir := range w.consumersOfPackage(cleanPkg) {
		mc := w.consumerModuleSchema(modDir)
		mergeCatalogSchema(c, mc)
	}
	resolveModelRelations(c)
	markModelSchema(c)
	return c
}

func (w *Workspace) consumerModuleSchema(modDir string) *Catalog {
	clean := filepath.Clean(modDir)
	w.consumerCatMu.Lock()
	if w.consumerCatCache == nil {
		w.consumerCatCache = map[string]*Catalog{}
	}
	if cached, ok := w.consumerCatCache[clean]; ok {
		w.consumerCatMu.Unlock()
		return cached
	}
	w.consumerCatMu.Unlock()

	mc := NewCatalog()
	mc.Root = clean
	indexModels(mc, clean)
	indexMigrationsWithWorkspace(mc, clean, w)

	w.consumerCatMu.Lock()
	w.consumerCatCache[clean] = mc
	w.consumerCatMu.Unlock()
	return mc
}

func mergeCatalogSchema(dst, src *Catalog) {
	if dst == nil || src == nil {
		return
	}
	for name, st := range src.Tables {
		dt := dst.ensure(name)
		if dt.Model == "" && st.Model != "" {
			dt.Model = st.Model
			dst.Models[dt.Model] = dt
		}
		if dt.Schema == "" {
			dt.Schema = st.Schema
		}
		if !dt.MigLoc.Valid() {
			dt.MigLoc = st.MigLoc
		}
		for _, col := range st.Columns {
			cp := *col
			dt.add(&cp)
		}
		for _, rel := range st.Relations {
			cp := *rel
			dt.addRelation(&cp)
		}
		if len(dt.Indexes) == 0 && len(st.Indexes) > 0 {
			dt.Indexes = append(dt.Indexes, st.Indexes...)
		}
	}
	for k, s := range src.Structs {
		if _, exists := dst.Structs[k]; !exists {
			dst.Structs[k] = s
		}
	}
}

// consumersOfPackage returns workspace module directories whose database/migrations*
// directly import pkgDir (computed lazily once per Workspace).
func (w *Workspace) consumersOfPackage(pkgDir string) []string {
	if w == nil || len(w.ModuleDirs) == 0 {
		return nil
	}
	w.consumerOnce.Do(func() {
		w.consumerModules = map[string][]string{}
		for _, modDir := range w.ModuleDirs {
			if !HasMigrationsDir(modDir) {
				continue
			}
			dbDir := filepath.Join(modDir, "database")
			seenForMod := map[string]bool{}
			_ = filepath.WalkDir(dbDir, func(p string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
					return nil
				}
				rel, _ := filepath.Rel(dbDir, p)
				if !strings.HasPrefix(filepath.ToSlash(rel), "migrations") {
					return nil
				}
				data, err := os.ReadFile(p)
				if err != nil {
					return nil
				}
				for _, impDir := range extractLocalImportDirs(w, p, string(data)) {
					cd := filepath.Clean(impDir)
					if !seenForMod[cd] {
						seenForMod[cd] = true
						w.consumerModules[cd] = append(w.consumerModules[cd], modDir)
					}
				}
				return nil
			})
		}
	})
	return w.consumerModules[filepath.Clean(pkgDir)]
}

// maskDownFunctions blanks out bodies of functions whose name contains "down"
// (case-insensitive, e.g. Down, CommercialBankSchemaDownSQL) while preserving
// newlines so byte offsets remain accurate.
func maskDownFunctions(fset *token.FileSet, f *ast.File, src string) string {
	if f == nil {
		return src
	}
	tf := fset.File(f.Pos())
	if tf == nil {
		return src
	}
	var b []byte
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil || fd.Name == nil {
			continue
		}
		if !strings.Contains(strings.ToLower(fd.Name.Name), "down") {
			continue
		}
		start := tf.Offset(fd.Body.Pos())
		end := tf.Offset(fd.Body.End())
		if start < 0 || end > len(src) || end <= start {
			continue
		}
		if b == nil {
			b = []byte(src)
		}
		for i := start; i < end; i++ {
			if b[i] != '\n' {
				b[i] = ' '
			}
		}
	}
	if b == nil {
		return src
	}
	return string(b)
}

// extractLocalImportDirs parses Go imports from a source file and resolves any
// that match local modules in ws.
func extractLocalImportDirs(ws *Workspace, path, src string) []string {
	if ws == nil || len(ws.Modules) == 0 {
		return nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ImportsOnly)
	if err != nil || f == nil {
		return nil
	}
	var dirs []string
	for _, imp := range f.Imports {
		if imp.Path == nil {
			continue
		}
		impPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if dir, ok := ws.ResolveImport(impPath); ok {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}
