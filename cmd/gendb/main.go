// gendb generates a db.json from a YAML schema using template tokens.
//
//	gendb -schema schema.yaml -o db.json [-seed 42]
//
// Token reference (only the listed tokens are valid):
//
//	{{seq}}                    — 1-based row index (number)
//	{{int:lo,hi}}              — random integer in [lo, hi] inclusive (number)
//	{{float:lo,hi}}            — random float in [lo, hi) (number)
//	{{bool}}                   — random boolean
//	{{oneof:a,b,c}}            — random pick from comma-separated list (string)
//	{{ref:resource.field}}     — random value of another resource's field
//
// Faker tokens (go-faker/faker v4):
//
//	{{name}} {{firstName}} {{lastName}}
//	{{email}} {{username}}
//	{{uuid}}
//	{{word}} {{sentence}} {{paragraph}}
//	{{url}} {{domain}} {{ipv4}} {{ipv6}} {{mac}}
//	{{phone}} {{date}} {{timestamp}}
//
// A field whose value is exactly one token (e.g. "{{int:1,5}}") is emitted as
// the native JSON type. A string with embedded tokens (e.g. "user-{{seq}}") is
// always emitted as a string.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	mathrand "math/rand"
	"math/rand/v2"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/go-faker/faker/v4"
	"github.com/goccy/go-yaml"
)

type Schema struct {
	Seed       int64                     `yaml:"seed"`
	Resources  map[string]Resource       `yaml:"resources"`
	Singletons map[string]any            `yaml:"singletons"`
	Order      []string                  `yaml:"order"` // optional dependency order
}

type Resource struct {
	Count  int            `yaml:"count"`
	Fields map[string]any `yaml:"fields"`
}

func main() {
	var (
		schemaPath = flag.String("schema", "schema.yaml", "schema YAML")
		outPath    = flag.String("o", "db.json", "output JSON file (- for stdout)")
		seedFlag   = flag.Int64("seed", 0, "PRNG seed (0 = use schema seed or random)")
	)
	flag.Parse()

	raw, err := os.ReadFile(*schemaPath)
	if err != nil {
		fatal(err)
	}
	var schema Schema
	if err := yaml.Unmarshal(raw, &schema); err != nil {
		fatal(fmt.Errorf("parse schema: %w", err))
	}

	seed := *seedFlag
	if seed == 0 {
		seed = schema.Seed
	}
	if seed != 0 {
		// Seed both our generator and go-faker so output is reproducible.
		faker.SetRandomSource(mathrand.NewSource(seed))
	}
	var r *rand.Rand
	if seed != 0 {
		r = rand.New(rand.NewPCG(uint64(seed), uint64(seed)^0x9E3779B97F4A7C15))
	} else {
		r = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	}

	g := &Generator{schema: &schema, r: r, resources: map[string][]map[string]any{}, building: map[string]bool{}}

	// Generate in a deterministic order. schema.Order wins; remaining
	// resources are appended in alphabetical order. (Without this, Go's
	// randomized map iteration would make seeded output non-reproducible.)
	seen := map[string]bool{}
	for _, name := range schema.Order {
		if _, err := g.ResourceData(name); err != nil {
			fatal(err)
		}
		seen[name] = true
	}
	rest := make([]string, 0, len(schema.Resources))
	for name := range schema.Resources {
		if !seen[name] {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	for _, name := range rest {
		if _, err := g.ResourceData(name); err != nil {
			fatal(err)
		}
	}

	out := map[string]any{}
	for name, data := range g.resources {
		anyData := make([]any, len(data))
		for i, row := range data {
			anyData[i] = row
		}
		out[name] = anyData
	}
	sNames := make([]string, 0, len(schema.Singletons))
	for k := range schema.Singletons {
		sNames = append(sNames, k)
	}
	sort.Strings(sNames)
	for _, name := range sNames {
		v, err := g.resolveValue(schema.Singletons[name], rowCtx{resource: name, index: 0})
		if err != nil {
			fatal(fmt.Errorf("singleton %s: %w", name, err))
		}
		out[name] = v
	}

	enc, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		fatal(err)
	}
	if *outPath == "-" {
		os.Stdout.Write(enc)
		os.Stdout.Write([]byte("\n"))
		return
	}
	if err := os.WriteFile(*outPath, enc, 0o644); err != nil {
		fatal(err)
	}
	fmt.Fprintf(os.Stderr, "wrote %s (%d bytes)\n", *outPath, len(enc))
}

type rowCtx struct {
	resource string
	index    int
}

type Generator struct {
	schema    *Schema
	r         *rand.Rand
	resources map[string][]map[string]any
	building  map[string]bool
}

func (g *Generator) ResourceData(name string) ([]map[string]any, error) {
	if data, ok := g.resources[name]; ok {
		return data, nil
	}
	if g.building[name] {
		return nil, fmt.Errorf("cycle in references involving %q", name)
	}
	g.building[name] = true
	defer delete(g.building, name)

	r, ok := g.schema.Resources[name]
	if !ok {
		return nil, fmt.Errorf("unknown resource %q", name)
	}
	fieldNames := make([]string, 0, len(r.Fields))
	for k := range r.Fields {
		fieldNames = append(fieldNames, k)
	}
	sort.Strings(fieldNames)
	out := make([]map[string]any, 0, r.Count)
	for i := 0; i < r.Count; i++ {
		row := map[string]any{}
		if _, has := r.Fields["id"]; !has {
			row["id"] = float64(i + 1)
		}
		for _, fname := range fieldNames {
			v, err := g.resolveValue(r.Fields[fname], rowCtx{resource: name, index: i})
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", name, fname, err)
			}
			row[fname] = v
		}
		out = append(out, row)
	}
	g.resources[name] = out
	return out, nil
}

func (g *Generator) resolveValue(v any, ctx rowCtx) (any, error) {
	switch vv := v.(type) {
	case string:
		return g.resolveString(vv, ctx)
	case []any:
		out := make([]any, len(vv))
		for i, item := range vv {
			r, err := g.resolveValue(item, ctx)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(vv))
		for k, item := range vv {
			r, err := g.resolveValue(item, ctx)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	default:
		return v, nil
	}
}

var tokenRE = regexp.MustCompile(`\{\{([^{}]+)\}\}`)

func (g *Generator) resolveString(s string, ctx rowCtx) (any, error) {
	trimmed := strings.TrimSpace(s)
	if m := tokenRE.FindStringSubmatchIndex(trimmed); m != nil && m[0] == 0 && m[1] == len(trimmed) {
		return g.evalToken(trimmed[m[2]:m[3]], ctx)
	}
	var firstErr error
	out := tokenRE.ReplaceAllStringFunc(s, func(match string) string {
		token := match[2 : len(match)-2]
		v, err := g.evalToken(token, ctx)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return match
		}
		return fmt.Sprint(v)
	})
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func (g *Generator) evalToken(token string, ctx rowCtx) (any, error) {
	name, args := token, ""
	if i := strings.Index(token, ":"); i >= 0 {
		name = token[:i]
		args = token[i+1:]
	}
	name = strings.TrimSpace(name)
	args = strings.TrimSpace(args)

	switch name {
	case "seq":
		return float64(ctx.index + 1), nil
	case "int":
		lo, hi, err := parseIntRange(args)
		if err != nil {
			return nil, err
		}
		return float64(lo + g.r.IntN(hi-lo+1)), nil
	case "float":
		lo, hi, err := parseFloatRange(args)
		if err != nil {
			return nil, err
		}
		return lo + g.r.Float64()*(hi-lo), nil
	case "bool":
		return g.r.IntN(2) == 0, nil
	case "oneof":
		opts := splitCSV(args)
		if len(opts) == 0 {
			return nil, fmt.Errorf("oneof: no options")
		}
		return opts[g.r.IntN(len(opts))], nil
	case "ref":
		return g.resolveRef(args)
	case "name":
		return faker.Name(), nil
	case "firstName":
		return faker.FirstName(), nil
	case "lastName":
		return faker.LastName(), nil
	case "email":
		return faker.Email(), nil
	case "username":
		return faker.Username(), nil
	case "uuid":
		// faker.UUIDHyphenated() uses crypto/rand and isn't seedable. Use our
		// own seeded PRNG so output is reproducible.
		var b [16]byte
		for i := range b {
			b[i] = byte(g.r.IntN(256))
		}
		b[6] = (b[6] & 0x0F) | 0x40 // v4
		b[8] = (b[8] & 0x3F) | 0x80 // RFC 4122 variant
		return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
	case "word":
		return faker.Word(), nil
	case "sentence":
		return faker.Sentence(), nil
	case "paragraph":
		return faker.Paragraph(), nil
	case "url":
		return faker.URL(), nil
	case "domain":
		return faker.DomainName(), nil
	case "ipv4":
		return faker.IPv4(), nil
	case "ipv6":
		return faker.IPv6(), nil
	case "mac":
		return faker.MacAddress(), nil
	case "phone":
		return faker.Phonenumber(), nil
	case "date":
		return faker.Date(), nil
	case "timestamp":
		return faker.Timestamp(), nil
	default:
		return nil, fmt.Errorf("unknown token %q", token)
	}
}

func (g *Generator) resolveRef(spec string) (any, error) {
	parts := strings.SplitN(spec, ".", 2)
	if len(parts) != 2 {
		return nil, fmt.Errorf("ref needs resource.field, got %q", spec)
	}
	target := strings.TrimSpace(parts[0])
	field := strings.TrimSpace(parts[1])
	data, err := g.ResourceData(target)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("ref %s: target has no rows", spec)
	}
	row := data[g.r.IntN(len(data))]
	v, ok := row[field]
	if !ok {
		return nil, fmt.Errorf("ref %s: no such field", spec)
	}
	return v, nil
}

func parseIntRange(s string) (int, int, error) {
	parts := strings.Split(s, ",")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("int needs lo,hi got %q", s)
	}
	lo, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	hi, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("int range %q: %v / %v", s, err1, err2)
	}
	if lo > hi {
		lo, hi = hi, lo
	}
	return lo, hi, nil
}

func parseFloatRange(s string) (float64, float64, error) {
	parts := strings.Split(s, ",")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("float needs lo,hi got %q", s)
	}
	lo, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	hi, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("float range %q: %v / %v", s, err1, err2)
	}
	if lo > hi {
		lo, hi = hi, lo
	}
	return lo, hi, nil
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "gendb:", err)
	os.Exit(1)
}
