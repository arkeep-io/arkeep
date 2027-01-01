package api

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/go-chi/chi/v5"
)

// TestAgentDocsServedWithoutAuth checks that /llms.txt and the OpenAPI
// document are public, have the right content type and are the embedded
// files.
func TestAgentDocsServedWithoutAuth(t *testing.T) {
	e := newTestEnv(t)
	// The GUI catch-all is mounted last, as in main.go: it must not take
	// these paths over.
	MountGUI(e.router, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})
	for _, tt := range []struct {
		path, contentType string
		want              []byte
	}{
		{"/llms.txt", "text/plain; charset=utf-8", llmsTxt},
		{"/api/v1/openapi.json", "application/json", openAPISpec},
	} {
		t.Run(tt.path, func(t *testing.T) {
			resp := e.get(t, tt.path, "")
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s = %d, want 200 without credentials", tt.path, resp.StatusCode)
			}
			if got := resp.Header.Get("Content-Type"); got != tt.contentType {
				t.Errorf("Content-Type = %q, want %q", got, tt.contentType)
			}
			if string(body) != string(tt.want) || len(body) == 0 {
				t.Errorf("GET %s did not serve the embedded file", tt.path)
			}
		})
	}
}

// TestLLMsTxtFollowsTheConvention checks the llms.txt structure: an H1 title,
// a blockquote summary, and a link to the OpenAPI document.
func TestLLMsTxtFollowsTheConvention(t *testing.T) {
	lines := strings.Split(string(llmsTxt), "\n")
	if !strings.HasPrefix(lines[0], "# ") {
		t.Errorf("first line %q is not an H1 title", lines[0])
	}
	if len(lines) < 3 || !strings.HasPrefix(lines[2], "> ") {
		t.Errorf("no blockquote summary after the title")
	}
	if !strings.Contains(string(llmsTxt), "/api/v1/openapi.json") {
		t.Errorf("llms.txt does not link the OpenAPI document")
	}
}

// registeredRoutes returns the router's routes as "METHOD /pattern", with
// every path parameter written {}.
func registeredRoutes(t *testing.T) map[string]bool {
	t.Helper()
	routes := make(map[string]bool)
	err := chi.Walk(newTestEnv(t).router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes[method+" "+normalizeRoute(route)] = true
		return nil
	})
	if err != nil {
		t.Fatalf("walk routes: %v", err)
	}
	return routes
}

var pathParam = regexp.MustCompile(`\{[^}]*\}`)

// normalizeRoute writes every path parameter {} and drops the trailing slash
// chi.Walk reports for some mounted routes.
func normalizeRoute(route string) string {
	route = pathParam.ReplaceAllString(route, "{}")
	if len(route) > 1 {
		route = strings.TrimSuffix(route, "/")
	}
	return route
}

// llmsEndpoint matches an endpoint written in llms.txt as `METHOD /api/v1/...`
// or `METHOD $ARKEEP/api/v1/...` (in a curl line, the method follows -X).
var llmsEndpoint = regexp.MustCompile("(GET|POST|PUT|PATCH|DELETE) [\"`]?(?:\\$ARKEEP)?(/api/v1/[^\\s\"`?]*)")

// TestLLMsTxtEndpointsExist checks that every endpoint llms.txt documents is
// a registered route, so the guide cannot point an agent at a path that does
// not exist.
func TestLLMsTxtEndpointsExist(t *testing.T) {
	routes := registeredRoutes(t)
	// Placeholders in examples (<policy id>) stand for a path parameter.
	text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(string(llmsTxt), "{}")
	found := 0
	for _, m := range llmsEndpoint.FindAllStringSubmatch(text, -1) {
		found++
		if key := m[1] + " " + normalizeRoute(m[2]); !routes[key] {
			t.Errorf("llms.txt documents %s, which is not a registered route", key)
		}
	}
	// curl lines without -X are GET requests.
	for _, m := range regexp.MustCompile(`curl -s "\$ARKEEP(/api/v1/[^"?]*)`).FindAllStringSubmatch(text, -1) {
		found++
		if key := "GET " + normalizeRoute(m[1]); !routes[key] {
			t.Errorf("llms.txt calls %s, which is not a registered route", key)
		}
	}
	if found < 30 {
		t.Errorf("found only %d endpoints in llms.txt; the pattern no longer matches how it writes them", found)
	}
}

// TestOpenAPISpecMatchesRouter checks that the OpenAPI document parses, and
// that every operation in it is a registered route.
func TestOpenAPISpecMatchesRouter(t *testing.T) {
	var spec struct {
		OpenAPI string                                `json:"openapi"`
		Paths   map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatalf("openapi.json does not parse: %v", err)
	}
	if !strings.HasPrefix(spec.OpenAPI, "3.") {
		t.Errorf("openapi = %q, want 3.x", spec.OpenAPI)
	}
	routes := registeredRoutes(t)
	methods := []string{"get", "post", "put", "patch", "delete"}
	ops := 0
	for path, item := range spec.Paths {
		for key := range item {
			if key == "parameters" || key == "summary" || key == "description" {
				continue
			}
			if !slices.Contains(methods, key) {
				t.Errorf("openapi.json %s: unexpected key %q", path, key)
				continue
			}
			ops++
			if route := strings.ToUpper(key) + " " + normalizeRoute(path); !routes[route] {
				t.Errorf("openapi.json documents %s, which is not a registered route", route)
			}
		}
	}
	if ops == 0 {
		t.Fatal("openapi.json documents no operation")
	}
}

// TestOpenAPISpecCoversLLMsTxt checks that every endpoint llms.txt lists as a
// bullet has an operation in the OpenAPI document, so the two describe the
// same API.
func TestOpenAPISpecCoversLLMsTxt(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatalf("openapi.json does not parse: %v", err)
	}
	documented := make(map[string]bool)
	for path, item := range spec.Paths {
		for method := range item {
			documented[strings.ToUpper(method)+" "+normalizeRoute(path)] = true
		}
	}
	bullet := regexp.MustCompile("(?m)^- `(GET|POST|PUT|PATCH|DELETE) (/api/v1/[^`?]*)`")
	for _, m := range bullet.FindAllStringSubmatch(string(llmsTxt), -1) {
		if key := m[1] + " " + normalizeRoute(m[2]); !documented[key] {
			t.Errorf("llms.txt lists %s, which openapi.json does not describe", key)
		}
	}
}

// TestOpenAPISpecOperateScopeMatchesTokens checks that the operations the
// OpenAPI document says an operate token may call are exactly
// apiTokenOperateRoutes (ADR 0030).
func TestOpenAPISpecOperateScopeMatchesTokens(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]struct {
			Description string `json:"description"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatalf("openapi.json does not parse: %v", err)
	}
	documented := make(map[string]bool)
	for path, item := range spec.Paths {
		for method, op := range item {
			if strings.Contains(op.Description, "operate or write API token") {
				documented[strings.ToUpper(method)+" "+path] = true
			}
		}
	}
	if !maps.Equal(documented, apiTokenOperateRoutes) {
		t.Errorf("openapi.json opens %v to an operate token, the server %v", documented, apiTokenOperateRoutes)
	}
}

// openAPISchema is the part of a JSON Schema the OpenAPI document uses to
// describe the shape of a value.
type openAPISchema struct {
	Ref        string                    `json:"$ref"`
	Properties map[string]*openAPISchema `json:"properties"`
	Items      *openAPISchema            `json:"items"`
}

// TestOpenAPISpecFieldsMatchHandlers checks that each schema of the OpenAPI
// document has exactly the fields of the struct its handler encodes or
// decodes, nested ones included.
func TestOpenAPISpecFieldsMatchHandlers(t *testing.T) {
	var spec struct {
		Components struct {
			Schemas map[string]*openAPISchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatalf("openapi.json does not parse: %v", err)
	}
	schemas := spec.Components.Schemas
	types := map[string]any{
		"Agent":                 agentResponse{},
		"Destination":           destinationResponse{},
		"DestinationCreate":     createDestinationRequest{},
		"DestinationUpdate":     updateDestinationRequest{},
		"DestinationEntry":      destinationEntryRequest{},
		"PolicyRef":             destinationUsageRef{},
		"RetentionScopeRequest": retentionScopeRequest{},
		"RetentionPreview":      retentionPreviewResponse{},
		"Policy":                policyResponse{},
		"PolicyDestination":     policyDestinationResponse{},
		"PolicyCreate":          createPolicyRequest{},
		"PolicyUpdate":          updatePolicyRequest{},
		"Job":                   jobResponse{},
		"JobDestination":        jobDestinationResponse{},
		"JobLog":                jobLogResponse{},
		"Snapshot":              snapshotResponse{},
		"RestoreRequest":        restoreRequest{},
		"Dashboard":             dashboardResponse{},
		"LoginRequest":          loginRequest{},
		"LoginResponse":         loginResponse{},
		"APITokenCreate":        createAPITokenRequest{},
		"APITokenCreated":       createdAPITokenResponse{},
	}
	for name := range schemas {
		// Written with a map (Error) or wrapped in one (DestinationInUse).
		if name == "Error" || name == "DestinationInUse" {
			continue
		}
		if _, ok := types[name]; !ok {
			t.Errorf("schema %s is not compared with a handler struct: add it to this test", name)
		}
	}

	// Filled in by the admin's list of all tokens only, which neither
	// document describes.
	undocumented := []string{"APITokenCreated.user_id", "APITokenCreated.user_email"}

	var compare func(path string, schema *openAPISchema, typ reflect.Type)
	compare = func(path string, schema *openAPISchema, typ reflect.Type) {
		for schema != nil && schema.Ref != "" {
			schema = schemas[strings.TrimPrefix(schema.Ref, "#/components/schemas/")]
		}
		if schema == nil {
			t.Errorf("%s: no schema", path)
			return
		}
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		switch {
		case typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.Struct:
			compare(path+"[]", schema.Items, typ.Elem())
		case typ.Kind() == reflect.Struct:
			fields := jsonFields(typ)
			for name, field := range fields {
				if slices.Contains(undocumented, path+"."+name) {
					continue
				}
				if property, ok := schema.Properties[name]; !ok {
					t.Errorf("openapi.json lacks %s.%s", path, name)
				} else {
					compare(path+"."+name, property, field)
				}
			}
			for name := range schema.Properties {
				if _, ok := fields[name]; !ok {
					t.Errorf("openapi.json has %s.%s, which the handler does not", path, name)
				}
			}
		}
	}
	for name, v := range types {
		compare(name, schemas[name], reflect.TypeOf(v))
	}
}

// jsonFields returns the fields encoding/json uses for a struct, by name,
// with those of embedded structs.
func jsonFields(typ reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type)
	for i := range typ.NumField() {
		f := typ.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case f.Anonymous && name == "":
			maps.Copy(fields, jsonFields(f.Type))
		case name != "" && name != "-":
			fields[name] = f.Type
		}
	}
	return fields
}
