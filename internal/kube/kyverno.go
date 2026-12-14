package kube

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"
)

// Kyverno: policies (kyverno.io ClusterPolicy/Policy and the CEL policies
// of policies.kyverno.io), policy reports (wgpolicyk8s.io, or openreports.io
// with recent versions), exceptions and update requests.

// Report API groups and kinds, in order of preference.
var ReportKinds = []struct{ Group, Kind string }{
	{"wgpolicyk8s.io", "PolicyReport"}, {"wgpolicyk8s.io", "ClusterPolicyReport"},
	{"openreports.io", "Report"}, {"openreports.io", "ClusterReport"},
}

// PolicyResult is one result of a policy report, with the resource it is
// about.
type PolicyResult struct {
	Policy     string
	Rule       string
	Result     string // pass, fail, warn, error, skip
	Message    string
	Severity   string
	Category   string
	APIVersion string
	Kind       string
	Namespace  string
	Name       string
	UID        string
}

// Resource names the resource of the result: "Kind ns/name".
func (p PolicyResult) Resource() string {
	if p.Namespace == "" {
		return p.Kind + " " + p.Name
	}
	return p.Kind + " " + p.Namespace + "/" + p.Name
}

type reportRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Namespace  string `json:"namespace"`
	UID        string `json:"uid"`
}

// ParseReport reads the results of a policy report. Each result names its
// resources, or the report has a scope (one report per resource, as Kyverno
// writes them since 1.10).
func ParseReport(u unstructured.Unstructured) []PolicyResult {
	var scope reportRef
	if raw, ok, _ := unstructured.NestedMap(u.Object, "scope"); ok {
		b, _ := json.Marshal(raw)
		_ = json.Unmarshal(b, &scope)
	}
	results, _, _ := unstructured.NestedSlice(u.Object, "results")
	var out []PolicyResult
	for _, r := range results {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		base := PolicyResult{
			Policy: s(m, "policy"), Rule: s(m, "rule"), Result: s(m, "result"), Message: s(m, "message"),
			Severity: s(m, "severity"), Category: s(m, "category"),
		}
		var refs []reportRef
		if res, ok := m["resources"].([]any); ok {
			b, _ := json.Marshal(res)
			_ = json.Unmarshal(b, &refs)
		}
		if len(refs) == 0 && scope.Name != "" {
			refs = []reportRef{scope}
		}
		if len(refs) == 0 {
			out = append(out, base)
			continue
		}
		for _, ref := range refs {
			pr := base
			pr.APIVersion, pr.Kind, pr.Namespace, pr.Name, pr.UID = ref.APIVersion, ref.Kind, ref.Namespace, ref.Name, ref.UID
			if pr.Namespace == "" {
				pr.Namespace = u.GetNamespace() // a namespaced report is about its namespace
			}
			out = append(out, pr)
		}
	}
	return out
}

func s(m map[string]any, k string) string {
	v, _ := m[k].(string)
	return v
}

// ReportSummary counts the results of a report by outcome.
type ReportSummary struct{ Pass, Fail, Warn, Error, Skip int }

// Add counts one result.
func (r *ReportSummary) Add(result string) {
	switch result {
	case "pass":
		r.Pass++
	case "fail":
		r.Fail++
	case "warn":
		r.Warn++
	case "error":
		r.Error++
	case "skip":
		r.Skip++
	}
}

// ResultsAbout keeps the results about one object: by UID when known,
// else by kind, namespace and name.
func ResultsAbout(results []PolicyResult, kind, ns, name, uid string) []PolicyResult {
	var out []PolicyResult
	for _, r := range results {
		if uid != "" && r.UID != "" {
			if r.UID == uid {
				out = append(out, r)
			}
			continue
		}
		if r.Kind == kind && r.Name == name && r.Namespace == ns {
			out = append(out, r)
		}
	}
	SortResults(out)
	return out
}

// resultRank orders results: failures first.
var resultRank = map[string]int{"fail": 0, "error": 1, "warn": 2, "skip": 3, "pass": 4}

// SortResults orders results by outcome (failures first), then policy and
// rule.
func SortResults(rs []PolicyResult) {
	sort.SliceStable(rs, func(i, j int) bool {
		a, b := rs[i], rs[j]
		if resultRank[a.Result] != resultRank[b.Result] {
			return resultRank[a.Result] < resultRank[b.Result]
		}
		if a.Policy != b.Policy {
			return a.Policy < b.Policy
		}
		return a.Rule < b.Rule
	})
}

// ---- policies -------------------------------------------------------------------

// PolicyMode tells how a policy handles violations: "Enforce" (blocks),
// "Audit" (reports), "Enforce+Audit" (rules differ) or "" (no validation).
// It reads validationFailureAction and the rules' validate.failureAction
// (kyverno.io), and validationActions (policies.kyverno.io).
func PolicyMode(obj map[string]any) string {
	if acts, ok, _ := unstructured.NestedStringSlice(obj, "spec", "validationActions"); ok {
		for _, a := range acts {
			if strings.EqualFold(a, "Deny") {
				return "Enforce"
			}
		}
		if len(acts) > 0 {
			return "Audit"
		}
		return ""
	}
	def := normMode(str2(obj, "spec", "validationFailureAction"))
	rules, _, _ := unstructured.NestedSlice(obj, "spec", "rules")
	modes := map[string]bool{}
	validates := 0
	for _, r := range rules {
		rm, _ := r.(map[string]any)
		v, ok := rm["validate"].(map[string]any)
		if !ok {
			continue
		}
		validates++
		mode := normMode(s(v, "failureAction"))
		if mode == "" {
			mode = def
		}
		if mode == "" {
			mode = "Audit" // Kyverno's default
		}
		modes[mode] = true
	}
	switch {
	case validates == 0:
		return ""
	case modes["Enforce"] && modes["Audit"]:
		return "Enforce+Audit"
	case modes["Enforce"]:
		return "Enforce"
	}
	return "Audit"
}

func normMode(m string) string {
	switch strings.ToLower(m) {
	case "enforce":
		return "Enforce"
	case "audit":
		return "Audit"
	}
	return ""
}

func str2(obj map[string]any, path ...string) string {
	v, _, _ := unstructured.NestedString(obj, path...)
	return v
}

// PolicyRules counts the rules of a kyverno.io policy (1 for a CEL policy).
func PolicyRules(obj map[string]any) int {
	rules, ok, _ := unstructured.NestedSlice(obj, "spec", "rules")
	if !ok {
		return 1
	}
	return len(rules)
}

// ModePatch builds the JSON patch that sets every validation of a policy to
// mode ("Enforce" or "Audit").
func ModePatch(obj map[string]any, mode string) (types.PatchType, []byte, error) {
	if mode != "Enforce" && mode != "Audit" {
		return "", nil, fmt.Errorf("invalid mode %q", mode)
	}
	var ops []map[string]any
	if acts, ok, _ := unstructured.NestedStringSlice(obj, "spec", "validationActions"); ok {
		var next []string
		for _, a := range acts {
			if !strings.EqualFold(a, "Deny") && !strings.EqualFold(a, "Audit") {
				next = append(next, a) // Warn stays
			}
		}
		if mode == "Enforce" {
			next = append([]string{"Deny"}, next...)
		} else {
			next = append([]string{"Audit"}, next...)
		}
		ops = append(ops, map[string]any{"op": "replace", "path": "/spec/validationActions", "value": next})
	} else {
		spec, _, _ := unstructured.NestedMap(obj, "spec")
		if _, ok := spec["validationFailureAction"]; ok {
			ops = append(ops, map[string]any{"op": "replace", "path": "/spec/validationFailureAction", "value": mode})
		}
		rules, _, _ := unstructured.NestedSlice(obj, "spec", "rules")
		for i, r := range rules {
			rm, _ := r.(map[string]any)
			v, ok := rm["validate"].(map[string]any)
			if !ok {
				continue
			}
			op := "add"
			if _, has := v["failureAction"]; has {
				op = "replace"
			}
			// Newer Kyverno wants the rule-level field; when the policy
			// only had the deprecated top-level one, keep using that.
			if op == "add" && len(ops) > 0 && ops[0]["path"] == "/spec/validationFailureAction" {
				continue
			}
			ops = append(ops, map[string]any{"op": op, "path": fmt.Sprintf("/spec/rules/%d/validate/failureAction", i), "value": mode})
		}
	}
	if len(ops) == 0 {
		return "", nil, fmt.Errorf("the policy has no validation rules")
	}
	b, err := json.Marshal(ops)
	return types.JSONPatchType, b, err
}

// ---- admission denials ----------------------------------------------------------------

var kyvernoBlocked = regexp.MustCompile(`(?s)admission webhook "([^"]*kyverno[^"]*)" denied the request:\s*(.*)`)

// KyvernoDenial explains a request Kyverno's webhook refused: one line per
// policy rule, "policy/rule: message". ok is false for other errors.
func KyvernoDenial(err string) (lines []string, ok bool) {
	m := kyvernoBlocked.FindStringSubmatch(err)
	if m == nil {
		return nil, false
	}
	body := m[2]
	var policy string
	for _, l := range strings.Split(body, "\n") {
		trim := strings.TrimSpace(l)
		if trim == "" {
			continue
		}
		switch {
		case strings.HasPrefix(trim, "resource ") && strings.Contains(trim, "was blocked"):
			lines = append(lines, "Kyverno blocked the change: "+strings.TrimSuffix(strings.TrimPrefix(trim, "resource "), " due to the following policies"))
		case !strings.HasPrefix(l, " ") && strings.HasSuffix(trim, ":"):
			policy = strings.TrimSuffix(trim, ":")
		case strings.HasPrefix(l, " ") && policy != "":
			rule, msg, found := strings.Cut(trim, ":")
			if !found {
				lines = append(lines, "  "+policy+": "+trim)
				continue
			}
			msg = strings.ReplaceAll(strings.Trim(strings.TrimSpace(msg), `'"`), "''", "'")
			msg = strings.TrimPrefix(msg, "validation error: ")
			lines = append(lines, fmt.Sprintf("  • %s/%s: %s", policy, rule, msg))
		default:
			lines = append(lines, trim)
		}
	}
	if len(lines) == 0 {
		lines = []string{"Kyverno blocked the change: " + strings.TrimSpace(body)}
	}
	return lines, true
}

// ---- exceptions -----------------------------------------------------------------------

// PolicyExceptionYAML is a PolicyException exempting the resource of a
// result from its policy rule, for the editor.
func PolicyExceptionYAML(apiVersion, ns string, r PolicyResult) string {
	name := strings.ToLower(r.Policy + "-" + r.Name)
	name = regexp.MustCompile(`[^a-z0-9-.]+`).ReplaceAllString(name, "-")
	if len(name) > 63 {
		name = strings.Trim(name[:63], "-.")
	}
	match := map[string]any{"kinds": []string{r.Kind}, "names": []string{r.Name}}
	if r.Namespace != "" {
		match["namespaces"] = []string{r.Namespace}
	}
	rules := []string{r.Rule}
	obj := map[string]any{
		"apiVersion": apiVersion,
		"kind":       "PolicyException",
		"metadata":   map[string]any{"name": name, "namespace": ns},
		"spec": map[string]any{
			"exceptions": []any{map[string]any{"policyName": r.Policy, "ruleNames": rules}},
			"match":      map[string]any{"any": []any{map[string]any{"resources": match}}},
		},
	}
	b, _ := yaml.Marshal(obj)
	return "# Exempts " + r.Resource() + " from " + r.Policy + "/" + r.Rule + ".\n" +
		"# Kyverno must allow exceptions in this namespace (--exceptionNamespace or\n" +
		"# the enablePolicyException flag, depending on the version).\n" + string(b)
}
