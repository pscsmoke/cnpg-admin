package web

import (
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/forecast"
	"github.com/pscsmoke/cnpg-admin/internal/core/inspect"
	"github.com/pscsmoke/cnpg-admin/internal/core/maintenance"
	"github.com/pscsmoke/cnpg-admin/internal/core/provision"
)

// APIVersion is the version of the public HTTP API. Paths under /api/v1
// keep their shape within a major version: fields may be added, none are
// removed or renamed. /api/ without a version is the dashboard's own and
// follows the newest version.
const APIVersion = "v1"

// router is what route registration needs from a ServeMux, so the routes
// can also be listed for the OpenAPI document.
type router interface {
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

type route struct{ method, path string }

type recorder struct{ routes []route }

func (r *recorder) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok || path == "/api/" {
		return
	}
	r.routes = append(r.routes, route{method, path})
}

// v1 serves /api/v1/... with the handlers of /api/....
func v1(mux http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/api/" + strings.TrimPrefix(r.URL.Path, "/api/v1/")
		r2.URL.RawPath = ""
		w.Header().Set("API-Version", APIVersion)
		mux.ServeHTTP(w, r2)
	})
}

// Typed request and response bodies for the endpoints scripts use most.
// Everything else is listed with a generic object body; the shapes are the
// JSON the dashboard itself sends and receives.
var (
	responseTypes = map[string]any{
		"GET /api/fleet":                 fleetResponse{},
		"GET /api/contexts/{ctx}/alerts": alertsView{},
		"GET " + clusterPath:             cluster.Detail{},
		clusterGet("config"):             cluster.Config{},
		clusterGet("tuning"):             cluster.Advice{},
		clusterGet("forecast"):           forecast.Result{},
		clusterGet("slots"):              cluster.Slots{},
		clusterGet("extensions"):         cluster.Extensions{},
		clusterGet("sessions"):           inspect.SessionReport{},
		clusterGet("statements"):         inspect.StatementReport{},
		clusterGet("services"):           cluster.ServiceSet{},
		clusterGet("scheduling"):         cluster.Scheduling{},
		clusterGet("db-maintenance"): struct {
			Runs  []maintenance.Run `json:"runs"`
			Tasks []string          `json:"tasks"`
		}{},
	}
	requestTypes = map[string]any{
		"POST /api/contexts/{ctx}/namespaces/{ns}/clusters/plan": provision.Request{},
		clusterPost("config/plan"):                               cluster.ConfigRequest{},
		clusterPost("slots/plan"):                                cluster.SlotsRequest{},
		clusterPost("extensions/plan"):                           cluster.ExtensionRequest{},
		clusterPost("extensions/remove/plan"):                    cluster.RemoveExtensionRequest{},
		clusterPost("services/plan"):                             cluster.ServiceRequest{},
		clusterPost("scheduling/plan"):                           cluster.SchedulingRequest{},
		clusterPost("db-maintenance/plan"):                       maintenance.Request{},
		"POST /api/plans/{id}/apply":                             applyRequest{},
	}
)

const clusterPath = "/api/clusters/{ctx}/{ns}/{name}"

func clusterGet(p string) string  { return "GET " + clusterPath + "/" + p }
func clusterPost(p string) string { return "POST " + clusterPath + "/" + p }

type fleetResponse struct {
	At      time.Time      `json:"at"`
	Results []fleetResult  `json:"results"`
	Counts  map[string]int `json:"counts"`
}

var paramRe = regexp.MustCompile(`\{([a-z]+)\}`)

var paramHelp = map[string]string{
	"ctx": "kubeconfig context", "ns": "namespace", "name": "CNPG cluster",
	"id": "plan id, from a /plan call", "schedule": "ScheduledBackup", "store": "ObjectStore",
	"pooler": "Pooler", "secret": "client certificate Secret", "db": "database",
}

// OpenAPI returns the OpenAPI 3.1 document for /api/v1.
func OpenAPI() ([]byte, error) {
	rec := &recorder{}
	(&Server{}).routes(rec)
	sort.SliceStable(rec.routes, func(i, j int) bool {
		if rec.routes[i].path != rec.routes[j].path {
			return rec.routes[i].path < rec.routes[j].path
		}
		return rec.routes[i].method < rec.routes[j].method
	})
	schemas := map[string]any{}
	g := &schemaGen{defs: schemas}
	g.schema(reflect.TypeOf(planView{}))
	g.schema(reflect.TypeOf(apiError{}))
	paths := map[string]map[string]any{}
	seen := map[string]int{}
	for _, rt := range rec.routes {
		key := rt.method + " " + rt.path
		p := "/api/v1/" + strings.TrimPrefix(rt.path, "/api/")
		if paths[p] == nil {
			paths[p] = map[string]any{}
		}
		op := map[string]any{"operationId": operationID(rt, seen), "tags": []string{tag(rt.path)}}
		var params []any
		for _, m := range paramRe.FindAllStringSubmatch(rt.path, -1) {
			params = append(params, map[string]any{"name": m[1], "in": "path", "required": true,
				"description": paramHelp[m[1]], "schema": map[string]string{"type": "string"}})
		}
		if params != nil {
			op["parameters"] = params
		}
		isPlan := strings.HasSuffix(rt.path, "/plan")
		switch {
		case isPlan:
			op["summary"] = "Check a change with the API server (dry run) and return it as a plan to apply"
		case strings.HasSuffix(rt.path, "/apply"):
			op["summary"] = "Apply a checked plan exactly as it was shown"
		}
		if rt.method == http.MethodPost || rt.method == http.MethodPut {
			body := map[string]any{"type": "object"}
			if t, ok := requestTypes[key]; ok {
				body = g.schema(reflect.TypeOf(t))
			}
			op["requestBody"] = map[string]any{"required": isPlan, "content": map[string]any{"application/json": map[string]any{"schema": body}}}
		}
		ok := map[string]any{"type": "object"}
		switch t, known := responseTypes[key]; {
		case isPlan:
			ok = map[string]any{"$ref": "#/components/schemas/Plan"}
		case known && t != nil:
			ok = g.schema(reflect.TypeOf(t))
		}
		errRef := map[string]any{"description": "error", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}}}
		op["responses"] = map[string]any{
			"200":     map[string]any{"description": "OK", "content": map[string]any{"application/json": map[string]any{"schema": ok}}},
			"default": errRef,
		}
		paths[p][strings.ToLower(rt.method)] = op
	}
	doc := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "cnpg-admin API",
			"version": APIVersion,
			"description": "The HTTP API behind the cnpg-admin web dashboard. Every change is two calls: POST .../plan checks it with the " +
				"Kubernetes API server (dry run) and returns a Plan; POST /api/v1/plans/{id}/apply applies it, with the plan's " +
				"confirm value when it has one. Plans expire after 10 minutes. Authenticate with Authorization: Bearer: the " +
				"session token in single-user mode, or an OIDC ID token for this dashboard's client in team mode.",
		},
		"servers":    []any{map[string]string{"url": "/"}},
		"security":   []any{map[string]any{"bearer": []string{}}},
		"paths":      paths,
		"components": map[string]any{"schemas": schemas, "securitySchemes": map[string]any{"bearer": map[string]string{"type": "http", "scheme": "bearer"}}},
	}
	return json.MarshalIndent(doc, "", "  ")
}

func (s *Server) openAPI(w http.ResponseWriter, _ *http.Request) {
	b, err := OpenAPI()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

func tag(path string) string {
	rest := strings.TrimPrefix(path, "/api/")
	switch {
	case strings.HasPrefix(rest, "clusters/"):
		parts := strings.Split(strings.TrimPrefix(path, clusterPath), "/")
		if len(parts) > 1 && parts[1] != "" {
			return "cluster " + parts[1]
		}
		return "cluster"
	case strings.HasPrefix(rest, "contexts/"):
		parts := strings.Split(rest, "/")
		return "context " + parts[len(parts)-1]
	}
	return strings.Split(rest, "/")[0]
}

func operationID(rt route, seen map[string]int) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(rt.method))
	for _, seg := range strings.Split(strings.TrimPrefix(rt.path, "/api/"), "/") {
		if seg == "" {
			continue
		}
		if strings.HasPrefix(seg, "{") {
			if p := strings.Trim(seg, "{}"); p != "ctx" && p != "ns" && p != "name" {
				b.WriteString("By" + strings.ToUpper(p[:1]) + p[1:])
			}
			continue
		}
		for _, w := range strings.FieldsFunc(seg, func(r rune) bool { return r == '-' || r == '_' }) {
			b.WriteString(strings.ToUpper(w[:1]) + w[1:])
		}
	}
	id := b.String()
	seen[id]++
	if n := seen[id]; n > 1 {
		id += strings.Repeat("X", n-1)
	}
	return id
}

// schemaGen turns Go types into JSON Schema, following encoding/json.
type schemaGen struct{ defs map[string]any }

var timeType = reflect.TypeOf(time.Time{})

func (g *schemaGen) schema(t reflect.Type) map[string]any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == timeType {
		return map[string]any{"type": "string", "format": "date-time"}
	}
	if t.Implements(reflect.TypeOf((*json.Marshaler)(nil)).Elem()) || reflect.PointerTo(t).Implements(reflect.TypeOf((*json.Marshaler)(nil)).Elem()) {
		return map[string]any{} // custom JSON: any
	}
	switch t.Kind() {
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if t.PkgPath() == "time" { // time.Duration
			return map[string]any{"type": "integer", "description": "nanoseconds"}
		}
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "contentEncoding": "base64"}
		}
		return map[string]any{"type": "array", "items": g.schema(t.Elem())}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": g.schema(t.Elem())}
	case reflect.Interface:
		return map[string]any{}
	case reflect.Struct:
		name := defName(t)
		if name != "" {
			if _, ok := g.defs[name]; !ok {
				g.defs[name] = map[string]any{} // placeholder against recursion
				g.defs[name] = g.object(t)
			}
			return map[string]any{"$ref": "#/components/schemas/" + name}
		}
		return g.object(t)
	}
	return map[string]any{}
}

func defName(t reflect.Type) string {
	if t.Name() == "" {
		return ""
	}
	pkg := t.PkgPath()
	pkg = pkg[strings.LastIndex(pkg, "/")+1:]
	n := t.Name()
	if pkg == "web" {
		if n == "planView" {
			return "Plan"
		}
		if n == "apiError" {
			return "Error"
		}
	}
	r := []rune(n)
	r[0] = unicode.ToUpper(r[0])
	if pkg == "web" {
		return string(r)
	}
	return strings.ToUpper(pkg[:1]) + pkg[1:] + string(r)
}

func (g *schemaGen) object(t reflect.Type) map[string]any {
	props := map[string]any{}
	var required []string
	g.fields(t, props, &required)
	out := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		sort.Strings(required)
		out["required"] = required
	}
	return out
}

func (g *schemaGen) fields(t reflect.Type, props map[string]any, required *[]string) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tagv := f.Tag.Get("json")
		if tagv == "-" || (!f.IsExported() && !f.Anonymous) {
			continue
		}
		name, opts, _ := strings.Cut(tagv, ",")
		if f.Anonymous && name == "" {
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				g.fields(ft, props, required)
				continue
			}
		}
		if name == "" {
			name = f.Name
		}
		props[name] = g.schema(f.Type)
		if !strings.Contains(opts, "omitempty") && !strings.Contains(opts, "omitzero") && f.Type.Kind() != reflect.Pointer {
			*required = append(*required, name)
		}
	}
}
