package router

import (
	"net/http"
	"strings"
)

// Params holds path parameters extracted during routing.
type Params struct {
	Keys   []string
	Values []string
}

// Get returns the value for a named path parameter.
func (p *Params) Get(key string) string {
	for i, k := range p.Keys {
		if k == key {
			return p.Values[i]
		}
	}
	return ""
}

func (p *Params) add(key, value string) {
	p.Keys = append(p.Keys, key)
	p.Values = append(p.Values, value)
}

func (p *Params) pop() {
	if len(p.Keys) > 0 {
		p.Keys = p.Keys[:len(p.Keys)-1]
		p.Values = p.Values[:len(p.Values)-1]
	}
}

// node represents a single segment in the path trie.
type node struct {
	children   map[string]*node
	paramChild *node
	paramName  string
	wildChild  *node
	wildName   string
	handler    http.Handler
	routeName  string
}

func newNode() *node {
	return &node{
		children: make(map[string]*node),
	}
}

// tree is a segment-based trie for URL path matching.
// Supports static segments, named parameters (:id), and wildcards (*).
type tree struct {
	root *node
}

func newTree() *tree {
	return &tree{root: newNode()}
}

// insert adds a handler for the given path pattern.
// Path patterns:
//   - /api/users       — static match
//   - /api/users/:id   — named parameter
//   - /static/*        — wildcard (matches rest of path)
func (t *tree) insert(pattern string, handler http.Handler, routeName string) {
	segments := splitPath(pattern)
	current := t.root

	for i, seg := range segments {
		if seg == "*" || strings.HasPrefix(seg, "*") {
			name := "filepath"
			if len(seg) > 1 {
				name = seg[1:]
			}
			if current.wildChild == nil {
				current.wildChild = newNode()
			}
			current.wildChild.wildName = name
			current.wildChild.handler = handler
			current.wildChild.routeName = routeName
			return
		}

		if strings.HasPrefix(seg, ":") {
			paramName := seg[1:]
			if current.paramChild == nil {
				current.paramChild = newNode()
				current.paramName = paramName
			}
			current = current.paramChild
			// If this is the last segment, set the handler
			if i == len(segments)-1 {
				current.handler = handler
				current.routeName = routeName
			}
			continue
		}

		child, ok := current.children[seg]
		if !ok {
			child = newNode()
			current.children[seg] = child
		}
		current = child

		if i == len(segments)-1 {
			current.handler = handler
			current.routeName = routeName
		}
	}

	// Handle root path
	if len(segments) == 0 {
		current.handler = handler
		current.routeName = routeName
	}
}

// lookup finds the handler for the given path.
// Returns the handler, route name, and extracted parameters.
func (t *tree) lookup(path string) (http.Handler, string, *Params) {
	segments := splitPath(path)
	params := &Params{}

	handler, routeName := t.root.search(segments, params)
	if handler != nil {
		return handler, routeName, params
	}
	return nil, "", nil
}

func (n *node) search(segments []string, params *Params) (http.Handler, string) {
	if len(segments) == 0 {
		return n.handler, n.routeName
	}

	seg := segments[0]
	rest := segments[1:]

	// 1. Static match (highest priority)
	if child, ok := n.children[seg]; ok {
		if h, name := child.search(rest, params); h != nil {
			return h, name
		}
	}

	// 2. Parameter match
	if n.paramChild != nil {
		params.add(n.paramName, seg)
		if h, name := n.paramChild.search(rest, params); h != nil {
			return h, name
		}
		params.pop()
	}

	// 3. Wildcard match (lowest priority, consumes all remaining segments)
	if n.wildChild != nil {
		remaining := strings.Join(segments, "/")
		params.add(n.wildChild.wildName, remaining)
		return n.wildChild.handler, n.wildChild.routeName
	}

	return nil, ""
}

// splitPath splits a URL path into non-empty segments.
// "/api/users/:id" → ["api", "users", ":id"]
// "/" → [] (empty)
func splitPath(path string) []string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}
