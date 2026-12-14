package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Schema is a field of a resource as the API server's OpenAPI v3 document
// describes it: the data of `kubectl explain`.
type Schema struct {
	Type        string // object, array, string, integer, number, boolean ("" = any)
	Format      string
	Description string
	Properties  map[string]*Schema
	Required    []string
	Items       *Schema // array elements
	Additional  *Schema // map values (additionalProperties)
	Enum        []string
	Default     any

	IntOrString     bool
	PreserveUnknown bool // any field is accepted below this one
}

// Fields returns the property names, sorted (required first is up to the
// caller).
func (s *Schema) Fields() []string {
	if s == nil {
		return nil
	}
	out := make([]string, 0, len(s.Properties))
	for k := range s.Properties {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// IsRequired reports whether field is required in s.
func (s *Schema) IsRequired(field string) bool {
	if s == nil {
		return false
	}
	for _, r := range s.Required {
		if r == field {
			return true
		}
	}
	return false
}

// TypeName is the type as kubectl explain prints it: <string>,
// <[]Container>, <map[string]string>, <Object>.
func (s *Schema) TypeName() string {
	if s == nil {
		return "<unknown>"
	}
	return "<" + s.typeName() + ">"
}

func (s *Schema) typeName() string {
	switch {
	case s.IntOrString:
		return "IntOrString"
	case s.Type == "array" && s.Items != nil:
		return "[]" + s.Items.typeName()
	case s.Type == "object" && len(s.Properties) == 0 && s.Additional != nil:
		return "map[string]" + s.Additional.typeName()
	case s.Type == "object" || len(s.Properties) > 0:
		return "Object"
	case s.Type == "":
		return "any"
	}
	return s.Type
}

// IsObject reports whether the field holds a mapping (with known fields or
// as a map).
func (s *Schema) IsObject() bool {
	return s != nil && (s.Type == "object" || len(s.Properties) > 0)
}

// Lookup follows a path of field names below s; "[]" steps into the items
// of an array, and any name steps into a map's values.
func (s *Schema) Lookup(path []string) *Schema {
	cur := s
	for _, p := range path {
		if cur == nil {
			return nil
		}
		switch {
		case p == "[]":
			cur = cur.Items
		case cur.Properties[p] != nil:
			cur = cur.Properties[p]
		case cur.Additional != nil:
			cur = cur.Additional
		default:
			return nil
		}
	}
	return cur
}

// Unknown reports whether field is not allowed in s (s has a fixed set of
// fields and field is not one of them).
func (s *Schema) Unknown(field string) bool {
	if s == nil || s.PreserveUnknown || s.Additional != nil || len(s.Properties) == 0 {
		return false
	}
	return s.Properties[field] == nil
}

// ---- loading --------------------------------------------------------------

type schemaCache struct {
	mu   sync.Mutex
	docs map[string]*openAPIDoc // by group/version path ("api/v1", "apis/apps/v1")
}

type openAPIDoc struct {
	raw   map[string]map[string]any // components.schemas
	built map[string]*Schema
	byGVK map[schema.GroupVersionKind]string
}

var schemas sync.Map // *Client → *schemaCache

func (c *Client) schemaCache() *schemaCache {
	v, _ := schemas.LoadOrStore(c, &schemaCache{docs: map[string]*openAPIDoc{}})
	return v.(*schemaCache)
}

// SchemaFor returns the schema of a kind, from the server's OpenAPI v3
// document of its group/version (cached per client).
func (c *Client) SchemaFor(ctx context.Context, gvk schema.GroupVersionKind) (*Schema, error) {
	path := "apis/" + gvk.Group + "/" + gvk.Version
	if gvk.Group == "" {
		path = "api/" + gvk.Version
	}
	sc := c.schemaCache()
	sc.mu.Lock()
	defer sc.mu.Unlock()
	doc, ok := sc.docs[path]
	if !ok {
		paths, err := c.Core.Discovery().OpenAPIV3().Paths()
		if err != nil {
			return nil, err
		}
		gv, ok := paths[path]
		if !ok {
			return nil, fmt.Errorf("no OpenAPI v3 document for %s", path)
		}
		raw, err := gv.Schema("application/json")
		if err != nil {
			return nil, err
		}
		doc, err = parseOpenAPI(raw)
		if err != nil {
			return nil, err
		}
		sc.docs[path] = doc
	}
	name, ok := doc.byGVK[gvk]
	if !ok {
		return nil, fmt.Errorf("no schema for %s", gvk)
	}
	return doc.build(name), nil
}

func parseOpenAPI(raw []byte) (*openAPIDoc, error) {
	var d struct {
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	doc := &openAPIDoc{raw: d.Components.Schemas, built: map[string]*Schema{}, byGVK: map[schema.GroupVersionKind]string{}}
	for name, s := range doc.raw {
		gvks, _ := s["x-kubernetes-group-version-kind"].([]any)
		for _, g := range gvks {
			m, _ := g.(map[string]any)
			gvk := schema.GroupVersionKind{Group: str(m["group"]), Version: str(m["version"]), Kind: str(m["kind"])}
			// Prefer the schema named after the kind (list kinds share GVKs in some documents).
			if prev, ok := doc.byGVK[gvk]; !ok || strings.HasSuffix(name, "."+gvk.Kind) && !strings.HasSuffix(prev, "."+gvk.Kind) {
				doc.byGVK[gvk] = name
			}
		}
	}
	return doc, nil
}

func str(v any) string { s, _ := v.(string); return s }

const refPrefix = "#/components/schemas/"

// build converts a named schema (memoized: the graph has cycles, e.g. CRD
// JSONSchemaProps).
func (d *openAPIDoc) build(name string) *Schema {
	if s, ok := d.built[name]; ok {
		return s
	}
	s := &Schema{}
	d.built[name] = s
	if raw, ok := d.raw[name]; ok {
		d.fill(s, raw)
	}
	return s
}

// fill sets s from a raw schema, resolving $ref and allOf.
func (d *openAPIDoc) fill(s *Schema, raw map[string]any) {
	if ref := str(raw["$ref"]); ref != "" {
		*s = *d.build(strings.TrimPrefix(ref, refPrefix))
	}
	if all, ok := raw["allOf"].([]any); ok {
		for _, a := range all {
			if m, ok := a.(map[string]any); ok {
				if ref := str(m["$ref"]); ref != "" {
					target := d.build(strings.TrimPrefix(ref, refPrefix))
					desc := s.Description
					*s = *target
					if desc != "" {
						s.Description = desc
					}
				} else {
					d.fill(s, m)
				}
			}
		}
	}
	if v := str(raw["description"]); v != "" {
		s.Description = v
	}
	if v := str(raw["type"]); v != "" {
		s.Type = v
	}
	if v := str(raw["format"]); v != "" {
		s.Format = v
	}
	if v, ok := raw["default"]; ok {
		s.Default = v
	}
	if b, _ := raw["x-kubernetes-int-or-string"].(bool); b {
		s.IntOrString = true
	}
	if b, _ := raw["x-kubernetes-preserve-unknown-fields"].(bool); b {
		s.PreserveUnknown = true
	}
	if req, ok := raw["required"].([]any); ok {
		s.Required = nil
		for _, r := range req {
			s.Required = append(s.Required, str(r))
		}
	}
	if en, ok := raw["enum"].([]any); ok {
		s.Enum = nil
		for _, e := range en {
			if v, ok := e.(string); ok {
				s.Enum = append(s.Enum, v)
			} else {
				s.Enum = append(s.Enum, fmt.Sprint(e))
			}
		}
	}
	if props, ok := raw["properties"].(map[string]any); ok {
		s.Properties = make(map[string]*Schema, len(props))
		for k, v := range props {
			if m, ok := v.(map[string]any); ok {
				p := &Schema{}
				d.fill(p, m)
				s.Properties[k] = p
			}
		}
	}
	if items, ok := raw["items"].(map[string]any); ok {
		s.Items = &Schema{}
		d.fill(s.Items, items)
	}
	switch ap := raw["additionalProperties"].(type) {
	case map[string]any:
		s.Additional = &Schema{}
		d.fill(s.Additional, ap)
	case bool:
		if ap {
			s.Additional = &Schema{}
		}
	}
}

// Explain renders a field like kubectl explain: the path and type, the
// description and the fields below it.
func Explain(path string, s *Schema) string {
	var b strings.Builder
	fmt.Fprintf(&b, "FIELD: %s %s\n", path, s.TypeName())
	if s.Default != nil {
		fmt.Fprintf(&b, "DEFAULT: %v\n", s.Default)
	}
	if len(s.Enum) > 0 {
		fmt.Fprintf(&b, "ENUM: %s\n", strings.Join(s.Enum, ", "))
	}
	b.WriteString("\nDESCRIPTION:\n")
	for _, l := range strings.Split(strings.TrimSpace(s.Description), "\n") {
		b.WriteString("    " + l + "\n")
	}
	target := s
	if s.Type == "array" && s.Items != nil {
		target = s.Items
	}
	if len(target.Properties) > 0 {
		b.WriteString("\nFIELDS:\n")
		for _, f := range target.Fields() {
			p := target.Properties[f]
			req := ""
			if target.IsRequired(f) {
				req = " -required-"
			}
			fmt.Fprintf(&b, "  %s\t%s%s\n", f, p.TypeName(), req)
			if first := firstLine(p.Description); first != "" {
				b.WriteString("    " + first + "\n")
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\n"); i >= 0 {
		s = s[:i]
	}
	return s
}
