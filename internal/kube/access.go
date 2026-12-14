package kube

import (
	"context"
	"sync"

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Access is a permission to check: a verb on a resource (and subresource),
// in a namespace ("" for cluster-scoped objects or all namespaces).
type Access struct {
	Verb        string
	Group       string
	Resource    string
	Subresource string
	Namespace   string
}

// AccessFor is the permission to use verb on r (and sub) in ns.
func AccessFor(verb string, r Resource, sub, ns string) Access {
	if !r.Namespaced {
		ns = ""
	}
	return Access{Verb: verb, Group: r.Group, Resource: r.Name, Subresource: sub, Namespace: ns}
}

// Permissions caches the answers of SelfSubjectAccessReviews for one
// connection: what the user may do, asked once per verb, resource and
// namespace.
type Permissions struct {
	mu      sync.Mutex
	known   map[Access]bool
	pending map[Access]bool
}

// Get returns the cached answer; known is false when it has not been asked.
func (p *Permissions) Get(a Access) (allowed, known bool) {
	if p == nil {
		return true, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	allowed, known = p.known[a]
	return allowed, known
}

// Missing returns the accesses of as neither known nor being checked, and
// marks them as being checked.
func (p *Permissions) Missing(as []Access) []Access {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.known == nil {
		p.known, p.pending = map[Access]bool{}, map[Access]bool{}
	}
	var out []Access
	for _, a := range as {
		if _, ok := p.known[a]; ok || p.pending[a] {
			continue
		}
		p.pending[a] = true
		out = append(out, a)
	}
	return out
}

// Set records an answer (Check does it; tests and callers that know).
func (p *Permissions) Set(a Access, allowed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.known == nil {
		p.known, p.pending = map[Access]bool{}, map[Access]bool{}
	}
	delete(p.pending, a)
	p.known[a] = allowed
}

// Check asks the API server about each access (concurrently) and caches
// the answers. Accesses the server cannot answer are taken as allowed: the
// action then fails with the server's own error.
func (c *Client) Check(ctx context.Context, as []Access) {
	var wg sync.WaitGroup
	for _, a := range as {
		wg.Add(1)
		go func(a Access) {
			defer wg.Done()
			ssar := &authv1.SelfSubjectAccessReview{Spec: authv1.SelfSubjectAccessReviewSpec{
				ResourceAttributes: &authv1.ResourceAttributes{
					Verb: a.Verb, Group: a.Group, Resource: a.Resource, Subresource: a.Subresource, Namespace: a.Namespace,
				},
			}}
			res, err := c.Core.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, ssar, metav1.CreateOptions{})
			allowed := err != nil || res.Status.Allowed || res.Status.EvaluationError != "" && !res.Status.Denied
			c.Perms.Set(a, allowed)
		}(a)
	}
	wg.Wait()
}
