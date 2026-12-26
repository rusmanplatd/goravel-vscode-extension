// Package indexer builds an in-memory catalog from Goravel models, migrations,
// config files, routes, and validation rules.
package indexer

import (
	"sort"
	"strings"
	"sync"
)

// Location is a 0-based position in a file.
type Location struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Col  int    `json:"col"`
}

func (l Location) Valid() bool { return l.File != "" }

// Column describes a table column.
type Column struct {
	Name       string   `json:"name"`
	GoName     string   `json:"goName"`
	GoType     string   `json:"goType"`
	SQLType    string   `json:"sqlType"`
	Doc        string   `json:"doc"`
	Example    string   `json:"example,omitempty"`
	Nullable   bool     `json:"nullable"`
	ForeignKey string   `json:"foreignKey,omitempty"` // target_table.target_col
	Loc        Location `json:"loc"`                  // Go model field
	MigLoc     Location `json:"migLoc"`               // migration column definition
	FromModel  bool     `json:"-"`
	FromLiveDB bool     `json:"-"`
}

// Relation describes a model relationship (BelongsTo, HasMany, HasOne, ManyToMany) or FK.
type Relation struct {
	Name        string   `json:"name"`        // Go field name on struct (e.g. "Province")
	TargetModel string   `json:"targetModel"` // e.g. "RefGeoProvince"
	TargetTable string   `json:"targetTable"` // e.g. "ref_geo_provinces"
	ForeignKey  string   `json:"foreignKey"`  // column on this table or target table (e.g. "province_id")
	References  string   `json:"references"`  // column on referenced table (e.g. "id")
	Loc         Location `json:"loc"`
}

// IndexItem describes a database index on a table.
type IndexItem struct {
	Columns []string `json:"columns"`
	Unique  bool     `json:"unique,omitempty"`
	Loc     Location `json:"loc,omitempty"`
}

// Table describes a table and the Go model backing it.
type Table struct {
	Name       string      `json:"name"`
	Schema     string      `json:"schema,omitempty"`
	Model      string      `json:"model"`
	Columns    []*Column   `json:"columns"`
	Relations  []*Relation `json:"relations,omitempty"`
	Indexes    []IndexItem `json:"indexes,omitempty"`
	Loc        Location    `json:"loc"`    // Go struct
	MigLoc     Location    `json:"migLoc"` // CREATE TABLE
	FromModel  bool        `json:"-"`
	FromLiveDB bool        `json:"-"`
	byName     map[string]*Column
}

// HasIndex reports whether col is the leading (or sole) column of an index or is "id".
func (t *Table) HasIndex(col string) bool {
	if t == nil {
		return false
	}
	if strings.EqualFold(col, "id") {
		return true
	}
	for _, idx := range t.Indexes {
		if len(idx.Columns) > 0 && strings.EqualFold(idx.Columns[0], col) {
			return true
		}
	}
	return false
}

func (t *Table) Column(name string) *Column {
	if t == nil {
		return nil
	}
	if t.byName == nil {
		for _, c := range t.Columns {
			if strings.EqualFold(c.Name, name) {
				return c
			}
		}
		return nil
	}
	return t.byName[strings.ToLower(name)]
}

func (t *Table) Relation(name string) *Relation {
	if t == nil {
		return nil
	}
	for _, r := range t.Relations {
		if strings.EqualFold(r.Name, name) {
			return r
		}
	}
	return nil
}

func (t *Table) add(c *Column) {
	if t.byName == nil {
		t.byName = map[string]*Column{}
	}
	key := strings.ToLower(c.Name)
	if old, ok := t.byName[key]; ok {
		if c.FromModel {
			old.FromModel = true
		}
		if c.FromLiveDB {
			old.FromLiveDB = true
		}
		if c.SQLType != "" {
			old.SQLType = c.SQLType
			old.Nullable = c.Nullable
			if c.MigLoc.Valid() {
				old.MigLoc = c.MigLoc
			}
		}
		if c.ForeignKey != "" {
			old.ForeignKey = c.ForeignKey
		}
		if old.GoName == "" && c.GoName != "" {
			old.GoName = c.GoName
			old.GoType = c.GoType
			old.Loc = c.Loc
		}
		return
	}
	t.byName[key] = c
	t.Columns = append(t.Columns, c)
}

func (t *Table) removeColumn(name string) {
	if t == nil || name == "" {
		return
	}
	key := strings.ToLower(name)
	if t.byName != nil {
		delete(t.byName, key)
	}
	filtered := t.Columns[:0]
	for _, c := range t.Columns {
		if !strings.EqualFold(c.Name, name) {
			filtered = append(filtered, c)
		}
	}
	t.Columns = filtered
}

func (t *Table) renameColumn(oldName, newName string) {
	if t == nil || oldName == "" || newName == "" {
		return
	}
	c := t.Column(oldName)
	if c == nil {
		return
	}
	t.removeColumn(oldName)
	c.Name = newName
	t.add(c)
}

func (t *Table) addRelation(r *Relation) {
	for _, existing := range t.Relations {
		if existing.Name != "" && strings.EqualFold(existing.Name, r.Name) {
			return
		}
		if r.Name == "" && existing.TargetTable == r.TargetTable && existing.ForeignKey == r.ForeignKey {
			return
		}
	}
	t.Relations = append(t.Relations, r)
}

// StructField is a Go struct field with the DB column it scans from.
type StructField struct {
	Col      string
	Alt      []string // other accepted column names (json tag, snake_case)
	GoName   string
	GoType   string
	Relation string // target model name if this is a relation field
	FK       string // gorm foreignKey tag
	Refs     string // gorm references tag
	Loc      Location
}

// StructInfo describes a Go struct in app/models or app/http/requests.
type StructInfo struct {
	Name   string
	Fields []StructField
	Embeds []string
	Loc    Location
}

func (s *StructInfo) Has(col string) *StructField {
	for i := range s.Fields {
		if strings.EqualFold(s.Fields[i].Col, col) {
			return &s.Fields[i]
		}
		for _, a := range s.Fields[i].Alt {
			if strings.EqualFold(a, col) {
				return &s.Fields[i]
			}
		}
	}
	return nil
}

// ConfigItem describes a configuration key in config/*.go.
type ConfigItem struct {
	Key     string   `json:"key"`     // e.g. "jwt.secret"
	EnvKey  string   `json:"envKey"`  // e.g. "JWT_SECRET"
	Default string   `json:"default"` // e.g. "\"\"" or "60"
	EnvVal  string   `json:"envVal,omitempty"`
	Doc     string   `json:"doc,omitempty"`
	Loc     Location `json:"loc"`
}

// RouteItem describes a registered HTTP route in routes/**/*.go.
type RouteItem struct {
	Method      string   `json:"method"`     // GET, POST, PUT, PATCH, DELETE, ANY
	Path        string   `json:"path"`       // e.g. "/api/geo/cities"
	Params      []string `json:"params,omitempty"`
	Middlewares []string `json:"middlewares,omitempty"`
	Handler     string   `json:"handler"`        // e.g. "CityController.Index"
	Controller  string   `json:"controller"`     // e.g. "CityController"
	Action      string   `json:"action"`         // e.g. "Index"
	Module      string   `json:"module"`         // e.g. "api_geo_app"
	View        string   `json:"view,omitempty"` // e.g. "auth/signin.tmpl"
	Loc         Location `json:"loc"`            // route registration line
	CtrlLoc     Location `json:"ctrlLoc"`        // controller method line
}

// CommandItem describes a custom Artisan command in app/console/commands/*.go.
type CommandItem struct {
	Signature   string   `json:"signature"`
	Description string   `json:"description"`
	StructName  string   `json:"structName"`
	Loc         Location `json:"loc"`
}

// RuleItem describes a built-in or custom validation rule.
type RuleItem struct {
	Name    string   `json:"name"`
	Custom  bool     `json:"custom"`
	Message string   `json:"message,omitempty"`
	Doc     string   `json:"doc,omitempty"`
	Loc     Location `json:"loc,omitempty"`
}

// MigrationItem describes a migration file in database/migrations*.
type MigrationItem struct {
	Name      string   `json:"name"`
	Signature string   `json:"signature,omitempty"`
	Folder    string   `json:"folder"`
	Table     string   `json:"table"`
	Status    string   `json:"status,omitempty"` // "applied" | "pending" | ""
	Batch     int      `json:"batch,omitempty"`
	Loc       Location `json:"loc"`
}

// SeederItem describes a database seeder in database/seeders.
type SeederItem struct {
	Name      string   `json:"name"`
	Signature string   `json:"signature"`
	Loc       Location `json:"loc"`
}

// ScheduleItem describes a scheduled task in app/console or bootstrap.
type ScheduleItem struct {
	Expr   string   `json:"expr"`
	Human  string   `json:"human"`
	Target string   `json:"target"`
	Loc    Location `json:"loc"`
}

// UnregisteredItem describes a migration, seeder, rule, command, event, listener, or job not registered in bootstrap/ or providers.
type UnregisteredItem struct {
	Kind       string   `json:"kind"` // migration | seeder | rule | command | event | listener | job
	Name       string   `json:"name"`
	StructName string   `json:"structName,omitempty"`
	PkgName    string   `json:"pkgName,omitempty"`
	File       string   `json:"file"`
	Loc        Location `json:"loc"`
}

// TranslationEntry describes a localized translation value in lang/<locale>/*.json.
type TranslationEntry struct {
	Locale string   `json:"locale"`
	Value  string   `json:"value"`
	Loc    Location `json:"loc"`
}

// GateItem describes an authorization gate defined via facades.Gate().Define("<ability>", ...).
type GateItem struct {
	Ability string   `json:"ability"`
	Loc     Location `json:"loc"`
}

// EventItem describes an Event struct in app/events and its registered Listeners.
type EventItem struct {
	Name      string     `json:"name"`
	Listeners []string   `json:"listeners,omitempty"`
	ListLocs  []Location `json:"listLocs,omitempty"`
	Loc       Location   `json:"loc"`
}

// JobItem describes a Queue Job struct in app/jobs.
type JobItem struct {
	Name      string   `json:"name"`
	Signature string   `json:"signature"`
	Loc       Location `json:"loc"`
}

// ObserverItem describes a Model Observer in app/observers and its lifecycle hooks.
type ObserverItem struct {
	Name  string   `json:"name"`
	Model string   `json:"model"`
	Hooks []string `json:"hooks,omitempty"`
	Loc   Location `json:"loc"`
}

// ScopeItem describes a reusable ORM Query Scope function in app/models.
type ScopeItem struct {
	Name  string   `json:"name"`
	Model string   `json:"model,omitempty"`
	Loc   Location `json:"loc"`
}

// TemplateInclude describes a {{ template "..." }} or {{ block "..." }} inclusion inside a template.
type TemplateInclude struct {
	Target      string   `json:"target"`
	PassDot     bool     `json:"passDot"`
	ContextExpr string   `json:"contextExpr,omitempty"`
	Loc         Location `json:"loc"`
}

// TemplateDefine describes a {{ define "name" }} block inside a template file.
type TemplateDefine struct {
	Name    string   `json:"name"`
	Loc     Location `json:"loc"`
	EndLine int      `json:"endLine"`
}

// TemplateFuncItem describes a custom template.FuncMap function registered in config/http.go or service providers.
type TemplateFuncItem struct {
	Name       string   `json:"name"`
	Signature  string   `json:"signature"`
	Params     []string `json:"params,omitempty"`
	ReturnType string   `json:"returnType,omitempty"`
	MinArgs    int      `json:"minArgs"`
	Variadic   bool     `json:"variadic"`
	Doc        string   `json:"doc,omitempty"`
	Loc        Location `json:"loc"`
}

// ViewCaller describes a Go call site (Make, First, Exists, path.View) referencing a view.
type ViewCaller struct {
	ViewName   string   `json:"viewName"`
	Method     string   `json:"method"` // Make | First | Exists | PathView
	Controller string   `json:"controller,omitempty"`
	Route      string   `json:"route,omitempty"`
	Loc        Location `json:"loc"`
}

// ViewItem describes an indexed template file from resources/views/ or a LoadViewsFrom package directory.
type ViewItem struct {
	Name        string            `json:"name"`                  // canonical relative view key (e.g. "admin/index.tmpl")
	RelDisplay  string            `json:"relDisplay"`            // workspace-relative path (e.g. "resources/views/shared.tmpl")
	Source      string            `json:"source"`                // "app" or "package"
	Loc         Location          `json:"loc"`                   // active winning template file
	PackageLocs []Location        `json:"packageLocs,omitempty"` // fallback/overridden package locations
	DefineName  string            `json:"defineName,omitempty"`  // name in {{ define "..." }}
	DefineLoc   Location          `json:"defineLoc,omitempty"`
	Defines     []TemplateDefine  `json:"defines,omitempty"`
	Includes    []TemplateInclude `json:"includes,omitempty"`
	IncludedBy  []string          `json:"includedBy,omitempty"`
	UsedVars    []string          `json:"usedVars,omitempty"`
	DirectVars  []string          `json:"directVars,omitempty"`
	PassesDot   bool              `json:"passesDot,omitempty"`
	IsEmpty     bool              `json:"isEmpty,omitempty"`
	Callers     []ViewCaller      `json:"callers,omitempty"`
}

// ViewVar describes a template variable passed via ctx.Response().View().Make("view", map[string]any{...}) or facades.View().Share("key", val).
type ViewVar struct {
	Key        string   `json:"key"`
	ValueExpr  string   `json:"valueExpr"`
	GoType     string   `json:"goType,omitempty"`
	Controller string   `json:"controller,omitempty"`
	Shared     bool     `json:"shared,omitempty"`
	Inherited  string   `json:"inherited,omitempty"`
	Loc        Location `json:"loc"`
}

// ProtoMethod describes an RPC method defined in a .proto file.
type ProtoMethod struct {
	Service string   `json:"service"`
	Method  string   `json:"method"`
	ReqType string   `json:"reqType,omitempty"`
	ResType string   `json:"resType,omitempty"`
	Loc     Location `json:"loc"`
}

// TableConstInfo describes an *OriginalTableName constant in app/models.
type TableConstInfo struct {
	Name      string   `json:"name"`
	TableName string   `json:"tableName"`
	Model     string   `json:"model,omitempty"`
	Loc       Location `json:"loc"`
}

// DBFunction describes an introspected database function or stored procedure.
type DBFunction struct {
	Schema     string `json:"schema,omitempty"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // FUNCTION | PROCEDURE
	ReturnType string `json:"returnType,omitempty"`
}

// Catalog holds all indexed project metadata.
type Catalog struct {
	mu                 sync.RWMutex
	Root               string
	LiveDBConnected    bool
	Tables             map[string]*Table                      // by table name (no schema)
	Models             map[string]*Table                      // by Go model name
	TableConsts        map[string]*TableConstInfo             // by constant identifier name
	DBFunctions        []*DBFunction                          // live DB functions & procedures
	Structs            map[string]*StructInfo                 // all structs in app/models and app/http/requests
	Configs            map[string]*ConfigItem                 // by dot key (e.g. "jwt.secret")
	EnvVars            map[string]string                      // by env var name from .env*
	Routes             []*RouteItem                           // all registered HTTP & gRPC routes
	Rules              map[string]*RuleItem                   // by rule signature
	Migrations         []*MigrationItem                       // all migration files
	Commands           []*CommandItem                         // custom Artisan commands
	Controllers        map[string]map[string]Location         // Controller -> Method -> Location
	Views              map[string]Location                    // relative view path (e.g. "auth/signin.tmpl") -> Location
	ViewItems          map[string]*ViewItem                   // relative view path -> rich ViewItem metadata
	ViewVars           map[string][]ViewVar                   // view name -> passed template variables
	SharedViewVars     map[string][]ViewVar                   // key -> global shared variables from View().Share(key, val)
	TemplateFuncs      map[string]*TemplateFuncItem           // custom template.FuncMap functions
	FuncReturns        map[string]string                      // function/method name -> return struct/model type
	PackageViewDirs    []string                               // absolute paths registered via LoadViewsFrom
	Middleware         map[string]Location                    // middleware name -> Location
	Seeders            []*SeederItem                          // database seeders
	Schedules          []*ScheduleItem                        // scheduled tasks
	Translations       map[string]map[string]TranslationEntry // key -> locale -> TranslationEntry
	Gates              map[string]*GateItem                   // ability -> GateItem
	Events             []*EventItem                           // indexed events and their listeners
	Listeners          map[string]Location                    // ListenerStruct -> Location
	Jobs               []*JobItem                             // indexed queue jobs
	Observers          []*ObserverItem                        // indexed model observers
	Scopes             []*ScopeItem                           // indexed model query scopes
	ProtoMethods       map[string]map[string]ProtoMethod      // Service -> Method -> ProtoMethod
	Unregistered       []*UnregisteredItem                    // items not wired in bootstrap/
	UnregisteredByFile map[string]*UnregisteredItem           // file path -> unregistered item
}

func NewCatalog() *Catalog {
	c := &Catalog{
		Tables:             map[string]*Table{},
		Models:             map[string]*Table{},
		TableConsts:        map[string]*TableConstInfo{},
		Structs:            map[string]*StructInfo{},
		Configs:            map[string]*ConfigItem{},
		EnvVars:            map[string]string{},
		Rules:              map[string]*RuleItem{},
		Controllers:        map[string]map[string]Location{},
		Views:              map[string]Location{},
		ViewItems:          map[string]*ViewItem{},
		ViewVars:           map[string][]ViewVar{},
		SharedViewVars:     map[string][]ViewVar{},
		TemplateFuncs:      map[string]*TemplateFuncItem{},
		FuncReturns:        map[string]string{},
		Middleware:         map[string]Location{},
		Translations:       map[string]map[string]TranslationEntry{},
		Gates:              map[string]*GateItem{},
		Listeners:          map[string]Location{},
		ProtoMethods:       map[string]map[string]ProtoMethod{},
		UnregisteredByFile: map[string]*UnregisteredItem{},
	}
	seedBuiltinRules(c)
	return c
}

// StripSchema turns `geo_app.ref_geo_cities` into `ref_geo_cities`.
func StripSchema(name string) string {
	name = strings.Trim(name, "\"`")
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	return strings.Trim(strings.ToLower(name), "\"`")
}

func (c *Catalog) Table(name string) *Table {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Tables[StripSchema(name)]
}

func (c *Catalog) Model(name string) *Table {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Models[name]
}

func (c *Catalog) Struct(name string) *StructInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Structs[name]
}

func (c *Catalog) Config(key string) *ConfigItem {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Configs[key]
}

func (c *Catalog) ConfigKeys() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.Configs))
	for k := range c.Configs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (c *Catalog) Rule(name string) *RuleItem {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Rules[name]
}

func (c *Catalog) RuleNames() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.Rules))
	for k := range c.Rules {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (c *Catalog) TableNames() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.Tables))
	for n := range c.Tables {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (c *Catalog) ensure(name string) *Table {
	name = StripSchema(name)
	t := c.Tables[name]
	if t == nil {
		t = &Table{Name: name}
		c.Tables[name] = t
	}
	return t
}

// RoutesForHandler returns all registered routes matching a controller and action.
func (c *Catalog) RoutesForHandler(controller, action string) []*RouteItem {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []*RouteItem
	for _, r := range c.Routes {
		if r.Controller == controller && r.Action == action {
			out = append(out, r)
		}
	}
	return out
}

// TranslationKeys returns all sorted translation keys in lang/.
func (c *Catalog) TranslationKeys() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.Translations))
	for k := range c.Translations {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// GateAbilities returns all sorted authorization gate ability names.
func (c *Catalog) GateAbilities() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.Gates))
	for k := range c.Gates {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// LookupView resolves a ViewItem by view name (with or without extension) or by {{ define }} name.
func (c *Catalog) LookupView(name string) *ViewItem {
	if c == nil || name == "" {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lookupViewUnlocked(name)
}

func (c *Catalog) lookupViewUnlocked(name string) *ViewItem {
	if c == nil || name == "" {
		return nil
	}
	clean := strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(name, "\\", "/")), "/")
	if vi := c.ViewItems[clean]; vi != nil {
		return vi
	}
	for _, ext := range []string{".tmpl", ".html", ".gohtml"} {
		if vi := c.ViewItems[clean+ext]; vi != nil {
			return vi
		}
	}
	for _, vi := range c.ViewItems {
		if vi.DefineName == clean || strings.TrimSuffix(vi.Name, ".tmpl") == clean || strings.TrimSuffix(vi.Name, ".html") == clean || strings.TrimSuffix(vi.Name, ".gohtml") == clean {
			return vi
		}
		for _, d := range vi.Defines {
			if d.Name == clean || d.Name == name {
				return vi
			}
		}
	}
	return nil
}

// ViewForPath resolves a ViewItem by its file path on disk (matching either primary Loc or PackageLocs).
func (c *Catalog) ViewForPath(filePath string) *ViewItem {
	if c == nil || filePath == "" {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	norm := strings.ReplaceAll(filePath, "\\", "/")
	for _, vi := range c.ViewItems {
		if strings.ReplaceAll(vi.Loc.File, "\\", "/") == norm {
			return vi
		}
		for _, pl := range vi.PackageLocs {
			if strings.ReplaceAll(pl.File, "\\", "/") == norm {
				return vi
			}
		}
	}
	return nil
}

// SQLSource controls which schema source is used by the SQL checker.
type SQLSource string

const (
	SQLSourceAuto   SQLSource = "auto"
	SQLSourceModel  SQLSource = "model"
	SQLSourceLiveDB SQLSource = "live-db"
	SQLSourceBoth   SQLSource = "both"
)

// BuildOptions configures project indexing in BuildWithOptions.
type BuildOptions struct {
	LiveDB    bool
	SQLSource SQLSource
	Workspace *Workspace
}

// ParseSQLSource parses a SQL checker source string ("auto", "model", "live-db", "both").
func ParseSQLSource(s string) (SQLSource, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "auto":
		return SQLSourceAuto, true
	case "model", "models":
		return SQLSourceModel, true
	case "live-db", "livedb", "live", "db":
		return SQLSourceLiveDB, true
	case "both", "all", "merged":
		return SQLSourceBoth, true
	default:
		return "", false
	}
}

// ResolveSQLSource resolves SQLSourceAuto based on whether live DB introspection is enabled.
func ResolveSQLSource(src SQLSource, liveDB bool) SQLSource {
	switch src {
	case SQLSourceModel, SQLSourceLiveDB, SQLSourceBoth:
		return src
	default:
		if liveDB {
			return SQLSourceBoth
		}
		return SQLSourceModel
	}
}

func markModelSchema(c *Catalog) {
	for _, t := range c.Tables {
		t.FromModel = true
		for _, col := range t.Columns {
			col.FromModel = true
		}
	}
}

// ForSQL returns a Catalog view whose Tables/Models reflect the requested SQL checker source.
func (c *Catalog) ForSQL(source SQLSource) *Catalog {
	if c == nil {
		return nil
	}
	eff := ResolveSQLSource(source, LiveDBEnabled)
	if eff == SQLSourceBoth {
		return c
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if eff == SQLSourceModel && !c.LiveDBConnected {
		return c
	}
	wantLive := eff == SQLSourceLiveDB
	clone := &Catalog{
		Root:               c.Root,
		LiveDBConnected:    c.LiveDBConnected,
		Tables:             make(map[string]*Table, len(c.Tables)),
		Models:             make(map[string]*Table, len(c.Models)),
		TableConsts:        c.TableConsts,
		DBFunctions:        c.DBFunctions,
		Structs:            c.Structs,
		Configs:            c.Configs,
		EnvVars:            c.EnvVars,
		Routes:             c.Routes,
		Rules:              c.Rules,
		Migrations:         c.Migrations,
		Commands:           c.Commands,
		Controllers:        c.Controllers,
		Views:              c.Views,
		ViewItems:          c.ViewItems,
		ViewVars:           c.ViewVars,
		SharedViewVars:     c.SharedViewVars,
		TemplateFuncs:      c.TemplateFuncs,
		FuncReturns:        c.FuncReturns,
		PackageViewDirs:    c.PackageViewDirs,
		Middleware:         c.Middleware,
		Seeders:            c.Seeders,
		Schedules:          c.Schedules,
		Translations:       c.Translations,
		Gates:              c.Gates,
		Events:             c.Events,
		Listeners:          c.Listeners,
		Jobs:               c.Jobs,
		Observers:          c.Observers,
		Scopes:             c.Scopes,
		ProtoMethods:       c.ProtoMethods,
		Unregistered:       c.Unregistered,
		UnregisteredByFile: c.UnregisteredByFile,
	}
	for k, t := range c.Tables {
		if wantLive && !t.FromLiveDB {
			continue
		}
		if !wantLive && !t.FromModel {
			continue
		}
		nt := *t
		nt.byName = nil
		nt.Columns = make([]*Column, 0, len(t.Columns))
		for _, col := range t.Columns {
			if wantLive && !col.FromLiveDB {
				continue
			}
			if !wantLive && !col.FromModel {
				continue
			}
			nc := *col
			nt.add(&nc)
		}
		clone.Tables[k] = &nt
		if nt.Model != "" {
			clone.Models[nt.Model] = &nt
		}
	}
	return clone
}

// Build indexes the project at root.
func Build(root string) *Catalog {
	return BuildWithOptions(root, BuildOptions{LiveDB: LiveDBEnabled, SQLSource: SQLSourceAuto})
}

// BuildWithOptions indexes the project at root with explicit build options.
func BuildWithOptions(root string, opts BuildOptions) *Catalog {
	c := NewCatalog()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Root = root
	indexModels(c, root)
	ws := opts.Workspace
	if ws == nil {
		ws = FindWorkspace(root)
	}
	indexMigrationsWithWorkspace(c, root, ws)
	resolveModelRelations(c)
	markModelSchema(c)
	indexConfigs(c, root)
	indexRoutes(c, root)
	indexGrpcRoutes(c, root)
	indexRules(c, root)
	indexRequests(c, root)
	indexCommands(c, root)
	indexViews(c, root)
	indexMiddleware(c, root)
	indexSeeders(c, root)
	indexSchedules(c, root)
	indexTranslations(c, root)
	indexGates(c, root)
	indexEventsAndJobs(c, root)
	indexObserversAndScopes(c, root)
	indexBootstrapRegistrations(c, root)
	liveDB := opts.LiveDB || LiveDBEnabled || opts.SQLSource == SQLSourceLiveDB || opts.SQLSource == SQLSourceBoth
	if liveDB {
		introspectLiveDBWithConfig(c, resolveDBConfigUnlocked(c))
	}
	return c
}
