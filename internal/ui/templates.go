package ui

import (
	"fmt"
	"strings"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Starting points for new resources: a curated template for the common
// kinds, otherwise one generated from the schema (required fields, with
// placeholder values).

var curatedTemplates = map[string]string{
	"pods": `metadata:
  name: example
  labels:
    app: example
spec:
  containers:
  - name: main
    image: nginx:stable
    ports:
    - containerPort: 80
`,
	"deployments.apps": `metadata:
  name: example
  labels:
    app: example
spec:
  replicas: 1
  selector:
    matchLabels:
      app: example
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: main
        image: nginx:stable
        ports:
        - containerPort: 80
        resources:
          requests:
            cpu: 50m
            memory: 64Mi
`,
	"statefulsets.apps": `metadata:
  name: example
spec:
  serviceName: example
  replicas: 1
  selector:
    matchLabels:
      app: example
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: main
        image: nginx:stable
        volumeMounts:
        - name: data
          mountPath: /data
  volumeClaimTemplates:
  - metadata:
      name: data
    spec:
      accessModes:
      - ReadWriteOnce
      resources:
        requests:
          storage: 1Gi
`,
	"daemonsets.apps": `metadata:
  name: example
spec:
  selector:
    matchLabels:
      app: example
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: main
        image: busybox:stable
        command: ["sleep", "infinity"]
`,
	"services": `metadata:
  name: example
spec:
  type: ClusterIP
  selector:
    app: example
  ports:
  - name: http
    port: 80
    targetPort: 80
`,
	"configmaps": `metadata:
  name: example
data:
  key: value
`,
	"secrets": `metadata:
  name: example
type: Opaque
stringData:
  key: value
`,
	"ingresses.networking.k8s.io": `metadata:
  name: example
spec:
  rules:
  - host: example.local
    http:
      paths:
      - path: /
        pathType: Prefix
        backend:
          service:
            name: example
            port:
              number: 80
`,
	"jobs.batch": `metadata:
  name: example
spec:
  backoffLimit: 2
  template:
    spec:
      restartPolicy: Never
      containers:
      - name: main
        image: busybox:stable
        command: ["sh", "-c", "echo hello"]
`,
	"cronjobs.batch": `metadata:
  name: example
spec:
  schedule: "0 * * * *"
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: OnFailure
          containers:
          - name: main
            image: busybox:stable
            command: ["sh", "-c", "date"]
`,
	"persistentvolumeclaims": `metadata:
  name: example
spec:
  accessModes:
  - ReadWriteOnce
  resources:
    requests:
      storage: 1Gi
`,
	"namespaces": `metadata:
  name: example
`,
	"serviceaccounts": `metadata:
  name: example
`,
	"httproutes.gateway.networking.k8s.io": `metadata:
  name: example
spec:
  parentRefs:
  - name: gateway
  hostnames:
  - example.local
  rules:
  - backendRefs:
    - name: example
      port: 80
`,
}

// templateFor returns the YAML of a new object of r in ns.
func templateFor(r kube.Resource, ns string, s *kube.Schema) string {
	apiVersion := r.Version
	if r.Group != "" {
		apiVersion = r.Group + "/" + r.Version
	}
	head := fmt.Sprintf("apiVersion: %s\nkind: %s\n", apiVersion, r.Kind)
	if t, ok := curatedTemplates[r.ID()]; ok {
		return head + withNamespace(t, r, ns)
	}
	var b strings.Builder
	b.WriteString(head)
	meta := "metadata:\n  name: example\n"
	b.WriteString(withNamespace(meta, r, ns))
	if s != nil {
		for _, f := range s.Fields() {
			if f == "apiVersion" || f == "kind" || f == "metadata" || f == "status" {
				continue
			}
			p := s.Properties[f]
			if s.IsRequired(f) || f == "spec" {
				writeSkeleton(&b, f, p, 0, 0)
			}
		}
	}
	return b.String()
}

func withNamespace(t string, r kube.Resource, ns string) string {
	if !r.Namespaced || ns == "" {
		return t
	}
	return strings.Replace(t, "metadata:\n  name: example\n", "metadata:\n  name: example\n  namespace: "+ns+"\n", 1)
}

// writeSkeleton writes field with its required sub-fields.
func writeSkeleton(b *strings.Builder, field string, s *kube.Schema, indent, depth int) {
	pad := strings.Repeat(" ", indent)
	switch {
	case s == nil:
		fmt.Fprintf(b, "%s%s: \n", pad, field)
	case s.Type == "array":
		if s.Items != nil && len(s.Items.Required) > 0 && depth < 5 {
			fmt.Fprintf(b, "%s%s:\n", pad, field)
			first := true
			for _, f := range s.Items.Fields() {
				if !s.Items.IsRequired(f) {
					continue
				}
				var sub strings.Builder
				writeSkeleton(&sub, f, s.Items.Properties[f], indent+2, depth+1)
				text := sub.String()
				if first {
					text = pad + "- " + strings.TrimPrefix(text, pad+"  ")
					first = false
				}
				b.WriteString(text)
			}
		} else {
			fmt.Fprintf(b, "%s%s: []\n", pad, field)
		}
	case s.IsObject():
		var req []string
		for _, f := range s.Fields() {
			if s.IsRequired(f) {
				req = append(req, f)
			}
		}
		if len(req) == 0 || depth >= 5 {
			fmt.Fprintf(b, "%s%s: {}\n", pad, field)
			return
		}
		fmt.Fprintf(b, "%s%s:\n", pad, field)
		for _, f := range req {
			writeSkeleton(b, f, s.Properties[f], indent+2, depth+1)
		}
	default:
		fmt.Fprintf(b, "%s%s: %s\n", pad, field, placeholder(s))
	}
}

func placeholder(s *kube.Schema) string {
	if len(s.Enum) > 0 {
		return s.Enum[0]
	}
	if s.Default != nil {
		return fmt.Sprint(s.Default)
	}
	switch s.Type {
	case "integer", "number":
		return "0"
	case "boolean":
		return "false"
	}
	return `""`
}
