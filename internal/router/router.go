package router

import (
	"context"
	"net/http"
	"strings"
)

type contextKey int

const (
	paramsKey    contextKey = iota
	routeNameKey contextKey = iota
)

// GetParams extracts path parameters from the request context.
func GetParams(r *http.Request) *Params {
	if p, ok := r.Context().Value(paramsKey).(*Params); ok {
		return p
	}
	return &Params{}
}

// GetRouteName extracts the matched route name from the request context.
func GetRouteName(r *http.Request) string {
	if name, ok := r.Context().Value(routeNameKey).(string); ok {
		return name
	}
	return ""
}

// Router dispatches HTTP requests to handlers based on host and path matching.
// Uses a separate trie per host, with a default trie for routes without host constraints.
type Router struct {
	hostTrees    map[string]*tree // host → tree
	defaultTree  *tree            // for routes with no host constraint
	methodsIndex map[string]map[string]struct{} // path pattern → set of allowed methods
}

// New creates an empty Router.
func New() *Router {
	return &Router{
		hostTrees:    make(map[string]*tree),
		defaultTree:  newTree(),
		methodsIndex: make(map[string]map[string]struct{}),
	}
}

// Handle registers a handler for the given host, path pattern, methods, and route name.
// If host is empty, the handler matches any host.
func (rt *Router) Handle(host, pattern string, methods []string, handler http.Handler, routeName string) {
	// Wrap handler with method checking
	wrapped := &methodHandler{
		methods: toMethodSet(methods),
		handler: handler,
	}

	t := rt.defaultTree
	if host != "" {
		if _, ok := rt.hostTrees[host]; !ok {
			rt.hostTrees[host] = newTree()
		}
		t = rt.hostTrees[host]
	}

	t.insert(pattern, wrapped, routeName)

	// Track methods per pattern for 405 responses
	if _, ok := rt.methodsIndex[pattern]; !ok {
		rt.methodsIndex[pattern] = make(map[string]struct{})
	}
	for _, m := range methods {
		rt.methodsIndex[pattern][strings.ToUpper(m)] = struct{}{}
	}
}

// ServeHTTP implements http.Handler.
func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Try host-specific tree first
	host := stripPort(r.Host)
	if t, ok := rt.hostTrees[host]; ok {
		if handler, routeName, params := t.lookup(r.URL.Path); handler != nil {
			ctx := context.WithValue(r.Context(), paramsKey, params)
			ctx = context.WithValue(ctx, routeNameKey, routeName)
			handler.ServeHTTP(w, r.WithContext(ctx))
			return
		}
	}

	// Fall back to default tree
	if handler, routeName, params := rt.defaultTree.lookup(r.URL.Path); handler != nil {
		ctx := context.WithValue(r.Context(), paramsKey, params)
		ctx = context.WithValue(ctx, routeNameKey, routeName)
		handler.ServeHTTP(w, r.WithContext(ctx))
		return
	}

	http.NotFound(w, r)
}

// methodHandler checks the request method before delegating.
type methodHandler struct {
	methods map[string]struct{} // empty means all methods allowed
	handler http.Handler
}

func (m *methodHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if len(m.methods) > 0 {
		if _, ok := m.methods[r.Method]; !ok {
			allowed := make([]string, 0, len(m.methods))
			for method := range m.methods {
				allowed = append(allowed, method)
			}
			w.Header().Set("Allow", strings.Join(allowed, ", "))
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
	}
	m.handler.ServeHTTP(w, r)
}

func toMethodSet(methods []string) map[string]struct{} {
	if len(methods) == 0 {
		return nil
	}
	s := make(map[string]struct{}, len(methods))
	for _, m := range methods {
		s[strings.ToUpper(m)] = struct{}{}
	}
	return s
}

func stripPort(host string) string {
	if i := strings.LastIndex(host, ":"); i != -1 {
		return host[:i]
	}
	return host
}
